package vmguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/google/uuid"
)

func withdrawMeasured(t *testing.T, p permittedMove, beforeWithdrawal func()) (localBook, localBook) {
	t.Helper()
	left, right := p.localBooks(t)
	q, principal := p.enrollment()
	ctx := t.Context()
	for _, b := range []localBook{left, right} {
		state, native := p.source.StateDir, p.sending
		if b.loc.Receiving {
			state, native = p.targetRequest.StateDir, p.receiving
		}
		c := b.open(t)
		must(t, c.RecordProposal(ctx, state, principal, q, native, currentApproval))
		must(t, c.remember(ctx, p.source.Order))
	}
	if beforeWithdrawal != nil {
		beforeWithdrawal()
	}
	for _, b := range []localBook{left, right} {
		must(t, b.open(t).WithdrawProposal(ctx, q.Request, currentApproval))
	}
	return left, right
}

func TestStoppedRecoveryRequiresExactOriginal(t *testing.T) {
	p := permissionCase(t, "dashboard")
	a, b := p.localBooks(t)
	q, principal := p.enrollment()
	state, o, ctx := p.source.StateDir, p.source.Order, t.Context()
	c := a.open(t)
	must(t, c.RecordProposal(ctx, state, principal, q, p.sending, currentApproval))
	wantFailure := func(c *StoppedCatalog, before StoppedOrder, id string, native NativeExclusion) {
		t.Helper()
		if c.RecoverProposal(ctx, state, principal, before, id, native, currentApproval) != ErrTransfer {
			t.Fatal("unexpected recovery")
		}
		if id != q.Request {
			if _, err := c.Resolve(ctx, id); err == nil {
				t.Fatal("published unchecked order")
			}
		}
	}
	wantFailure(c, o, uuid.NewString(), p.sending)
	must(t, c.remember(ctx, o))
	wantFailure(c, o, uuid.NewString(), p.sending)
	must(t, c.WithdrawProposal(ctx, q.Request, currentApproval))
	for _, name := range []string{"request", "initiator", "transaction", "destination", "epoch", "checksum", "placement", "closed id", "interlock", "wrong catalog", "previous boot", "collision"} {
		t.Run(name, func(t *testing.T) {
			next, local, old, native := uuid.NewString(), c, o, p.sending
			switch name {
			case "request":
				old.Request = uuid.NewString()
			case "initiator":
				old.Initiator = p.owner.Node
			case "transaction":
				old.Offer.Grant.Transaction = uuid.NewString()
			case "destination":
				old.Offer.Grant.Destination = uuid.NewString()
			case "epoch":
				old.Offer.Grant.Epoch++
			case "checksum":
				old.Offer.Manifest.SHA256 = principal
			case "placement":
				old.To[0] ^= 1
			case "closed id":
				next = q.Request
			case "interlock":
				native = lateError{}
			case "wrong catalog":
				local = b.open(t)
			case "previous boot":
				previous := a
				previous.host.boot = uuid.NewString()
				local = previous.open(t)
			case "collision":
				existing := q
				existing.Request = next
				must(t, local.RecordProposal(ctx, state, principal, existing, p.sending, currentApproval))
			}
			wantFailure(local, old, next, native)
		})
	}
	p.positions(t, "fenced", "")
}

func TestStoppedRecoveryRetainsTerminalDecisions(t *testing.T) {
	p := permissionCase(t, "dashboard")
	a, _ := withdrawMeasured(t, p, nil)
	q, principal := p.enrollment()
	state, o, ctx := p.source.StateDir, p.source.Order, t.Context()
	next := o
	next.Request = uuid.NewString()
	c := a.open(t)
	// Crash after the order is synced and before the approval is saved.
	must(t, c.remember(ctx, next))
	if _, err := c.ApprovedProposal(ctx, state, next.Request, principal); err == nil {
		t.Fatal("order alone supplied permission")
	}
	must(t, c.RecoverProposal(ctx, state, principal, o, next.Request, p.sending, currentApproval))
	c = a.open(t)
	q.Request = next.Request
	if c.RecordProposal(ctx, state, principal, q, p.sending, currentApproval) == nil {
		t.Fatal("ordinary retry replaced recovery")
	}
	got, err := c.ApprovedProposal(ctx, state, next.Request, principal)
	if err != nil || got != q {
		t.Fatal("lost replacement", err)
	}
	for _, name := range []string{proposalName(o.Request), orderName(o.Request), orderName(next.Request)} {
		path := filepath.Join(a.ledger.Dir, name)
		must(t, os.Rename(path, path+".held"))
		if _, err = c.ApprovedProposal(ctx, state, next.Request, principal); err == nil {
			t.Fatal("missing local recovery evidence")
		}
		if c.RecoverProposal(ctx, state, principal, o, next.Request, p.sending, currentApproval) == nil {
			t.Fatal("recreated missing evidence")
		}
		must(t, os.Rename(path+".held", path))
	}
	must(t, c.WithdrawProposal(ctx, next.Request, currentApproval))
	if c.RecoverProposal(ctx, state, principal, o, next.Request, p.sending, currentApproval) == nil {
		t.Fatal("revived a withdrawn recovery")
	}
	must(t, federation.SuspendRemote(state))
	if c.RecoverProposal(ctx, state, principal, next, uuid.NewString(), p.sending, currentApproval) == nil {
		t.Fatal("suspended peer")
	}
	p.positions(t, "fenced", "")
}

func TestStoppedRecoveryRequiresCurrentInstallation(t *testing.T) {
	for _, reason := range []string{"pending launch", "writer", "missing disk", "replaced disk", "receipt", "lost authority", "lost floor", "withdrawn during verification"} {
		t.Run(reason, func(t *testing.T) {
			p := permissionCase(t, "source")
			_, right := withdrawMeasured(t, p, func() { p.run(t, true) })
			_, principal := p.enrollment()
			c := right.open(t)
			dir := filepath.Dir(p.dst.d.disk)
			active := currentApproval
			switch reason {
			case "writer":
				holdWriting(t, p.dst.d.disk)
			case "pending launch":
				guard := p.inspectFinal(t, p.dst.read(t))
				_, err := guard.ReserveStart()
				must(t, err)
			case "missing disk":
				must(t, os.Rename(p.dst.d.disk, p.dst.d.disk+".held"))
			case "replaced disk":
				must(t, os.Rename(p.dst.d.disk, p.dst.d.disk+".held"))
				must(t, os.WriteFile(p.dst.d.disk, p.data, 0600))
			case "receipt":
				update(t, filepath.Join(dir, receiptName(p.offer.Grant)), 0, "damaged")
			case "lost authority":
				must(t, os.Rename(filepath.Join(p.receiver.Dir, p.intent.Workload+".json"), filepath.Join(dir, "saved")))
			case "lost floor":
				must(t, os.Rename(filepath.Join(p.receiver.Dir, p.intent.Workload+".lock"), filepath.Join(dir, "saved")))
			case "withdrawn during verification":
				calls := 0
				active = func() bool { calls++; return calls < 4 }
			}
			req := uuid.NewString()
			if c.RecoverProposal(t.Context(), p.targetRequest.StateDir, principal, p.source.Order, req, p.receiving, active) == nil {
				t.Fatal("accepted changed local state")
			}
			if _, err := c.Resolve(t.Context(), req); err == nil {
				t.Fatal("published order after failed check")
			}
			if _, err := p.guard.ReserveStart(); err == nil {
				t.Fatal("source could start")
			}
		})
	}
}

func TestStoppedRecoveryResumesPrivatePrefix(t *testing.T) {
	p := permissionCase(t, "destination")
	left, right := withdrawMeasured(t, p, func() { p.interrupt(t, false, 400000) })
	_, principal := p.enrollment()
	partial, err := os.Stat(p.path())
	must(t, err)
	if partial.Size() < 200000 {
		t.Fatal("missing retained prefix")
	}
	old := p.source.Order
	next := old
	next.Request = uuid.NewString()
	for _, b := range []localBook{left, right} {
		req, native := &p.source, p.sending
		if b.loc.Receiving {
			req, native = &p.targetRequest, p.receiving
		}
		c := b.open(t)
		must(t, c.RecoverProposal(t.Context(), req.StateDir, principal, old, next.Request, native, currentApproval))
		req.Principal = principal
		req.Order = next
		req.Authorize = func(ctx context.Context, o StoppedOrder) error {
			q, err := c.ApprovedProposal(ctx, req.StateDir, o.Request, principal)
			if err != nil || o != next || q.Intent != p.intent {
				return ErrTransfer
			}
			return c.Current(ctx, o)
		}
	}
	p.confirm(t)
	if int64(p.transfer(t, true, 0)) >= int64(len(p.data))-partial.Size()/2 {
		t.Fatal("discarded prefix")
	}
	p.positions(t, "transferred", "owner")
}
