package vmguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func currentApproval() bool { return true }

func (p permittedMove) enrollment() (StoppedProposal, string) {
	return StoppedProposal{p.source.Order.Request, p.source.Order.Initiator, p.intent}, strings.Repeat("e", 64)
}

func TestLocalVMApprovalOnRestart(t *testing.T) {
	p := permissionCase(t, "dashboard")
	left, right := p.localBooks(t)
	q, account := p.enrollment()
	ctx := t.Context()
	for _, side := range []struct {
		book   localBook
		state  string
		native NativeExclusion
	}{{left, p.source.StateDir, p.sending}, {right, p.targetRequest.StateDir, p.receiving}} {
		c := side.book.open(t)
		if _, err := c.ApprovedProposal(ctx, side.state, q.Request, account); err != ErrTransfer {
			t.Fatal("approval without local action")
		}
		must(t, c.RecordProposal(ctx, side.state, account, q, side.native, currentApproval))
		path := filepath.Join(side.book.ledger.Dir, proposalName(q.Request))
		data, err := os.ReadFile(path)
		must(t, err)
		st, err := os.Stat(path)
		must(t, err)
		if st.Mode().Perm() != 0600 || len(data) > stoppedRecordLimit {
			t.Fatal("public or oversized record")
		}
		for _, secret := range []string{account, side.state, side.book.loc.Approval.RelativeDisk, side.book.loc.Approval.UUID, p.send.Access.Review, p.receiveReview.Access.Review} {
			if secret == "" || bytes.Contains(data, []byte(secret)) {
				t.Fatal("private state published")
			}
		}
		c = side.book.open(t)
		got, err := c.ApprovedProposal(ctx, side.state, q.Request, account)
		if err != nil || got != q {
			t.Fatal("worker failed to reconstruct approval")
		}
		must(t, c.RecordProposal(ctx, side.state, account, q, side.native, currentApproval))
		again, err := os.ReadFile(path)
		must(t, err)
		if !bytes.Equal(data, again) {
			t.Fatal("retry replaced local approval")
		}
		other := q
		other.Initiator = q.Intent.Destination
		if c.RecordProposal(ctx, side.state, account, other, side.native, currentApproval) == nil {
			t.Fatal("conflicting initiator replaced consent")
		}
		if _, err := c.ApprovedProposal(ctx, side.state, q.Request, strings.Repeat("a", 64)); err == nil {
			t.Fatal("another account")
		}
		if _, err := c.Resolve(ctx, q.Request); err == nil {
			t.Fatal("approval created an order")
		}
		p.positions(t, "fenced", "")
		if c.WithdrawProposal(ctx, q.Request, func() bool { return false }) == nil {
			t.Fatal("withdrawn without local authority")
		}
		_, err = c.ApprovedProposal(ctx, side.state, q.Request, account)
		must(t, err)
		must(t, c.WithdrawProposal(ctx, q.Request, currentApproval))
		c = side.book.open(t)
		must(t, c.WithdrawProposal(ctx, q.Request, currentApproval))
		if _, err := c.ApprovedProposal(ctx, side.state, q.Request, account); err == nil {
			t.Fatal("withdrawal lost")
		}
		if c.RecordProposal(ctx, side.state, account, q, side.native, currentApproval) == nil {
			t.Fatal("withdrawn request reactivated")
		}
		after, err := os.ReadFile(path)
		must(t, err)
		for _, s := range []string{q.Intent.Workload, q.Intent.Transaction, account} {
			if bytes.Contains(after, []byte(s)) {
				t.Fatal("withdrawal retained proposal details")
			}
		}
	}
	p.positions(t, "fenced", "")
}

type lateError struct{}

func (lateError) WithStopped(_ context.Context, _ Approval, fn func() error) error {
	if err := fn(); err != nil {
		return err
	}
	return errors.New("interlock release failed")
}

func TestLocalVMApprovalRequiresAuthority(t *testing.T) {
	p := permissionCase(t, "source")
	a, b := p.localBooks(t)
	q, account := p.enrollment()
	for _, reason := range []string{"account", "no callback", "inactive", "wrong peer", "malformed", "different fence", "reservation", "missing", "skipped", "late error", "cancelled", "read only"} {
		t.Run(reason, func(t *testing.T) {
			c := a.open(t)
			state, native, active := p.source.StateDir, p.sending, currentApproval
			input, who := q, account
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch reason {
			case "account":
				who = "other"
			case "no callback":
				active = nil
			case "inactive":
				active = func() bool { return false }
			case "wrong peer":
				state = p.targetRequest.StateDir
			case "malformed":
				input.Request = "../invalid"
			case "different fence":
				input.Intent.Transaction = uuid.NewString()
			case "reservation":
				input.Intent.Epoch++
			case "missing":
				native = nil
			case "skipped":
				native = skip{}
			case "late error":
				native = lateError{}
			case "cancelled":
				cancel()
			case "read only":
				c = b.open(t)
				state, native = p.targetRequest.StateDir, p.receiving
				grant, err := federation.AccessFor(state, q.Intent.Source)
				must(t, err)
				grant.Allow.Workloads = false
				must(t, federation.SetAccess(state, grant))
			}
			if err := c.RecordProposal(ctx, state, who, input, native, active); err != ErrTransfer {
				t.Fatal("unverified approval")
			}
			if _, err := os.Lstat(filepath.Join(c.ledger.Dir, proposalName(q.Request))); !os.IsNotExist(err) {
				t.Fatal("published before verification")
			}
		})
	}
}

func TestLocalVMApprovalIntegrity(t *testing.T) {
	for _, what := range []string{"missing", "copy", "renamed", "link", "mode", "attribute", "damaged", "disk", "vault", "new boot", "controller", "peer", "changed state", "truncated"} {
		t.Run(what, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			left, _ := p.localBooks(t)
			ctx := t.Context()
			c := left.open(t)
			q, account := p.enrollment()
			state := p.source.StateDir
			must(t, c.RecordProposal(ctx, state, account, q, p.sending, currentApproval))
			path := filepath.Join(left.ledger.Dir, proposalName(q.Request))
			data, err := os.ReadFile(path)
			must(t, err)
			switch what {
			case "missing":
				must(t, os.Rename(path, path+".saved"))
			case "copy":
				must(t, os.Rename(path, path+".saved"))
				must(t, os.WriteFile(path, data, 0600))
			case "renamed":
				q.Request = uuid.NewString()
				must(t, os.Rename(path, filepath.Join(left.ledger.Dir, proposalName(q.Request))))
			case "link":
				must(t, os.Link(path, path+".alias"))
			case "mode":
				must(t, os.Chmod(path, 0640))
			case "attribute":
				must(t, unix.Setxattr(path, "user.changed", []byte("test"), 0))
			case "damaged":
				data[len(data)-1] ^= 1
				must(t, os.WriteFile(path, data, 0600))
			case "disk":
				must(t, os.Rename(p.src.d.disk, p.src.d.disk+".old"))
				rawFile(t, p.src.d.disk, p.src.a)
			case "vault":
				must(t, os.Rename(left.ledger.Dir, left.ledger.Dir+".old"))
				must(t, os.Mkdir(left.ledger.Dir, 0700))
				must(t, os.Rename(filepath.Join(left.ledger.Dir+".old", proposalName(q.Request)), path))
			case "new boot":
				left.host.boot = uuid.NewString()
				c = left.open(t)
			case "controller", "peer":
				member := q.Initiator
				if what == "peer" {
					member = q.Intent.Destination
				}
				grant, err := federation.AccessFor(state, member)
				must(t, err)
				must(t, federation.SetAccess(state, grant))
			case "changed state":
				state = p.targetRequest.StateDir
			case "truncated":
				must(t, os.Truncate(path, 31))
			}
			got, err := c.ApprovedProposal(ctx, state, q.Request, account)
			if err != ErrTransfer || got != (StoppedProposal{}) {
				t.Fatal("stale approval")
			}
			if text := fmt.Sprintf("%#v", recordedProposal{Binding: account}); strings.Contains(text, account) {
				t.Fatal("logged binding")
			}
		})
	}
}

func TestLocalVMApprovalWithdrawalWinsRetry(t *testing.T) {
	p := permissionCase(t, "dashboard")
	left, _ := p.localBooks(t)
	q, account := p.enrollment()
	ctx := t.Context()
	c := left.open(t)
	must(t, c.RecordProposal(ctx, p.source.StateDir, account, q, p.sending, currentApproval))
	second := left.open(t)
	delayed := &agreementChange{native: p.sending, at: 1, change: func() {
		must(t, second.WithdrawProposal(ctx, q.Request, currentApproval))
	}}
	if c.RecordProposal(ctx, p.source.StateDir, account, q, delayed, currentApproval) == nil || delayed.at != 0 {
		t.Fatal("a delayed publication replaced a withdrawal")
	}
	if _, err := left.open(t).ApprovedProposal(ctx, p.source.StateDir, q.Request, account); err == nil {
		t.Fatal("withdrawal lost after restart")
	}
	p.positions(t, "fenced", "")
}
