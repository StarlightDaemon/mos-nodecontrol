package vmguard

import (
	"bytes"
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

func (x routeCase) unfenced(t *testing.T) {
	t.Helper()
	phase, epoch, g, err := x.owner.Inspect(x.intent.Workload)
	must(t, err)
	if phase != "owner" || epoch != 1 || g != (migration.Grant{}) {
		t.Fatal("unexpected source fence")
	}
	phase, _, _, err = x.receiver.Inspect(x.intent.Workload)
	must(t, err)
	if phase != "" {
		t.Fatal("changed destination")
	}
}

func unfencedMove(t *testing.T) permittedMove {
	t.Helper()
	x := routeFixture(t, false)
	return x.orderFor(t, x.owner.Node)
}

func (p permittedMove) fencePair(t *testing.T, left, right localBook) (StoppedFence, StoppedFence) {
	t.Helper()
	q, account := p.enrollment()
	ctx := t.Context()
	for _, side := range []struct {
		book   localBook
		dir    string
		native NativeExclusion
	}{{left, p.source.StateDir, p.sending}, {right, p.targetRequest.StateDir, p.receiving}} {
		must(t, side.book.open(t).RecordProposal(ctx, side.dir, account, q, side.native, currentApproval))
	}
	a, err := left.open(t).PlanFence(ctx, p.source.StateDir, account, q, p.sending, exactProposal(q), currentApproval)
	must(t, err)
	b, err := right.open(t).PlanFence(ctx, p.targetRequest.StateDir, account, q, p.receiving, exactProposal(q), currentApproval)
	must(t, err)
	return a, b
}

func exchangeFences(t *testing.T, a, b StoppedFence, loseReply, success bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	x, y := net.Pipe()
	left, right := &captureConn{Conn: x}, &captureConn{Conn: y}
	if loseReply {
		b.agreement.native = &dropReceipt{base: b.agreement.native, wire: right}
	}
	result := make(chan error, 1)
	go func() { result <- a.Fence(ctx, left) }()
	dest := b.Fence(ctx, right)
	src := <-result
	if ctx.Err() != nil || success && (src != nil || dest != nil) || !success && (src != ErrTransfer || dest != ErrTransfer) {
		t.Fatal("unexpected fence result", src, dest, ctx.Err())
	}
	for _, wire := range []*captureConn{left, right} {
		if wire.Len() > 16<<10 {
			t.Fatal("unexpected fence size")
		}
		for _, private := range []string{a.principal, a.agreement.proposal.Request, a.agreement.proposal.Intent.Workload, "private-disk-marker"} {
			if private != "" && bytes.Contains(wire.Bytes(), []byte(private)) {
				t.Fatal("exposed private state")
			}
		}
	}
}

func TestStoppedFenceLossAndRetry(t *testing.T) {
	p := unfencedMove(t)
	left, right := p.localBooks(t)
	a, b := p.fencePair(t, left, right)
	p.unfenced(t)
	q, _ := p.enrollment()
	if _, err := left.open(t).PlanStopped(t.Context(), p.source.StateDir, q, p.sending, exactProposal(q)); err == nil {
		t.Fatal("measurement before start denial")
	}
	exchangeFences(t, a, b, true, false)
	p.positions(t, "fenced", "")
	exchangeFences(t, a, b, false, false)
	for _, side := range []localBook{left, right} {
		if _, err := side.open(t).Resolve(t.Context(), q.Request); err == nil {
			t.Fatal("published a measurement while fencing")
		}
	}
	a, b = p.fencePair(t, left, right)
	exchangeFences(t, a, b, false, true)
	p.positions(t, "fenced", "")
	first, second := p.propose(t, left, right, q)
	if exchangeProposals(t, first, second, true) != p.source.Order.Reference() {
		t.Fatal("unexpected order after retry")
	}
}

func TestStoppedFenceRefusesChange(t *testing.T) {
	for _, name := range []string{"source approval", "destination approval", "start", "writer", "slot", "account", "permission", "native", "skipped", "intent", "layout", "during source check"} {
		t.Run(name, func(t *testing.T) {
			p := unfencedMove(t)
			left, right := p.localBooks(t)
			a, b := p.fencePair(t, left, right)
			q, _ := p.enrollment()
			var run migration.VMRun
			switch name {
			case "source approval":
				must(t, left.open(t).WithdrawProposal(t.Context(), q.Request, currentApproval))
			case "destination approval":
				must(t, right.open(t).WithdrawProposal(t.Context(), q.Request, currentApproval))
			case "start":
				var err error
				run, err = p.guard.ReserveStart()
				must(t, err)
			case "writer":
				other, err := os.OpenFile(p.src.d.disk, os.O_WRONLY, 0)
				must(t, err)
				defer other.Close()
			case "slot":
				must(t, os.WriteFile(p.dst.d.disk, []byte("occupied"), 0600))
			case "account":
				a.active = func() bool { return false }
			case "permission":
				allowMove(t, p.receiveReview.StateDir, p.owner.Node)
			case "native":
				b.agreement.native = lateError{}
			case "skipped":
				a.agreement.native = skip{}
			case "intent":
				b.agreement.proposal.Intent.Transaction = uuid.NewString()
			case "layout":
				loc := b.agreement.catalog.locations[q.Intent.Workload]
				loc.Definition.portable[0] ^= 1
				b.agreement.catalog.locations[q.Intent.Workload] = loc
			case "during source check":
				c := left.open(t)
				a.agreement.native = &agreementChange{native: p.sending, at: 1, change: func() {
					if err := c.WithdrawProposal(t.Context(), q.Request, currentApproval); err != nil {
						t.Error(err)
					}
				}}
			}
			exchangeFences(t, a, b, false, false)
			p.unfenced(t)
			if run != (migration.VMRun{}) {
				must(t, p.guard.Recheck(run))
			}
		})
	}
}

func TestStoppedFenceMissingCapacity(t *testing.T) {
	p := unfencedMove(t)
	_, right := p.localBooks(t)
	// Request an unavailable capacity without creating a large file.
	right.loc.Approval.Bytes = 1 << 52
	native := exclusive{a: right.loc.Approval}
	c := right.open(t)
	q, account := p.enrollment()
	ctx, state := t.Context(), p.targetRequest.StateDir
	must(t, c.RecordProposal(ctx, state, account, q, native, currentApproval))
	if _, err := c.PlanFence(ctx, state, account, q, native, exactProposal(q), currentApproval); err != ErrTransfer {
		t.Fatal("insufficient destination capacity")
	}
	p.unfenced(t)
}

func TestStoppedFenceSeparateFromAgreement(t *testing.T) {
	p := permissionCase(t, "dashboard")
	left, right := p.localBooks(t)
	a, _ := p.fencePair(t, left, right)
	q, _ := p.enrollment()
	_, b := p.propose(t, left, right, q)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	x, y := net.Pipe()
	result := make(chan error, 1)
	go func() { result <- a.Fence(ctx, x) }()
	ref, err := b.Agree(ctx, y)
	if <-result != ErrTransfer || err != ErrTransfer || ref != "" || ctx.Err() != nil {
		t.Fatal("measurement proof crossed into start denial")
	}
	p.positions(t, "fenced", "")
}
