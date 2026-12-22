package vmguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Each side has a valid local decision about the same disk. Mismatched
// orders must still fail during the connection proof, before copying.
func TestStoppedPermitRequiresOneCommonOrder(t *testing.T) {
	for _, why := range []string{"other-request", "other-controller", "other-source", "other-target"} {
		t.Run(why, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			switch why {
			case "other-request":
				p.source.Order.Request = uuid.NewString()
			case "other-controller":
				p.targetRequest.Order.Initiator = p.owner.Node
			case "other-source":
				p.targetRequest.Order.From[0] ^= 1
			case "other-target":
				p.source.Order.To[0] ^= 1
			}
			p.source.Authorize = taskCheck(p.source.Order)
			p.targetRequest.Authorize = taskCheck(p.targetRequest.Order)
			p.confirm(t)
			if p.transfer(t, false, 0) > len(p.data)/2 {
				t.Fatal("sent disk for mismatched order")
			}
			if _, err := os.Stat(p.path()); !os.IsNotExist(err) {
				t.Fatal("unexpected staging")
			}
			p.positions(t, "fenced", "")
		})
	}
}

func TestStoppedPermitRechecksAtConfirmation(t *testing.T) {
	for _, why := range []string{"expired", "actor", "request", "source", "target", "initiator-access", "no-authority", "cancel", "lost-record"} {
		t.Run(why, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			ctx := t.Context()
			q := p.source
			r, err := p.stopped().ReviewStopped(ctx, q)
			must(t, err)
			if why == "target" {
				q = p.targetRequest
				r, err = p.target.ReviewStopped(ctx, q)
				must(t, err)
			}
			switch why {
			case "expired":
				r.expires = time.Now()
			case "actor":
				q.Principal = "other"
			case "request":
				q.Order.Request = uuid.NewString()
				q.Authorize = taskCheck(q.Order)
			case "source":
				must(t, os.Rename(p.src.d.disk, p.src.d.disk+".old"))
				rawFile(t, p.src.d.disk, p.src.a)
			case "target":
				parent := filepath.Dir(p.dst.d.disk)
				must(t, os.Rename(parent, parent+".old"))
				must(t, os.Mkdir(parent, 0700))
				must(t, unix.Setxattr(parent, access, aclBytes(p.dst.a.RuntimeUID, true), 0))
			case "initiator-access":
				allowMove(t, q.StateDir, q.Order.Initiator)
			case "no-authority":
				q.Authorize = nil
			case "cancel":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			case "lost-record":
				file := filepath.Join(p.owner.Dir, p.intent.Workload+".json")
				must(t, os.Rename(file, file+".before"))
			}
			if _, err = r.Confirm(ctx, q); err != ErrTransfer {
				t.Fatal("stale confirmation")
			}
			if _, err = r.Confirm(t.Context(), p.source); err != ErrTransfer {
				t.Fatal("failed confirmation replayable")
			}
			if d, err := r.snapshot.store.current(); err != nil || d != (decision{}) {
				t.Fatal("stale request changed the store")
			}
		})
	}
}

func TestStoppedPermitConcurrentReviews(t *testing.T) {
	p := permissionCase(t, "source")
	a, err := p.stopped().ReviewStopped(t.Context(), p.source)
	must(t, err)
	b, err := p.stopped().ReviewStopped(t.Context(), p.source)
	must(t, err)
	begin := make(chan struct{})
	results := make(chan error, 4)
	for _, review := range []StoppedReview{a, a, b, b} {
		go func() {
			<-begin
			_, err := review.Confirm(t.Context(), p.source)
			results <- err
		}()
	}
	close(begin)
	count := 0
	for range 4 {
		switch <-results {
		case nil:
			count++
		case ErrTransfer:
		default:
			t.Fatal("unexpected confirmation error")
		}
	}
	if count != 1 {
		t.Fatalf("expected a single winner, got %d", count)
	}
}

type controllerChange struct {
	at        int
	dir, node string
	base      NativeExclusion
	changed   bool
}

func (x *controllerChange) WithStopped(ctx context.Context, a Approval, run func() error) error {
	x.at--
	if x.at == 0 {
		old, err := federation.AccessFor(x.dir, x.node)
		if err != nil {
			return err
		}
		old.Allow.Workloads = false
		if err = federation.SetAccess(x.dir, old); err != nil {
			return err
		}
		old, err = federation.AccessFor(x.dir, x.node)
		if err != nil {
			return err
		}
		old.Allow.Workloads = true
		if err = federation.SetAccess(x.dir, old); err != nil {
			return err
		}
		x.changed = true
	}
	return x.base.WithStopped(ctx, a, run)
}

func TestStoppedPermitControllerChangeDuringHandover(t *testing.T) {
	for _, op := range []struct {
		step     string
		source   bool
		at       int
		from, to string
	}{
		{"send", true, 1, "fenced", ""},
		{"install", false, 1, "fenced", ""},
		{"release", true, 2, "fenced", "prepared"},
		{"accept", false, 2, "relinquished", "prepared"},
		{"confirm", true, 3, "relinquished", "owner"},
	} {
		t.Run(op.step, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			p.confirm(t)
			stopped := p
			c := &controllerChange{at: op.at, node: p.source.Order.Initiator}
			if op.source {
				c.dir = p.source.StateDir
				c.base = p.sending
				stopped.sending = c
			} else {
				c.dir = p.targetRequest.StateDir
				c.base = p.receiving
				stopped.receiving = c
			}
			stopped.transfer(t, false, 0)
			if !c.changed {
				t.Fatal("never reached transition")
			}
			p.positions(t, op.from, op.to)
			p.transfer(t, false, 0)
			p.positions(t, op.from, op.to)
			p.confirm(t)
			p.transfer(t, true, 0)
			p.positions(t, "transferred", "owner")
		})
	}
}
