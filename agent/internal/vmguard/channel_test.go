package vmguard

import (
	"bytes"
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
	"github.com/google/uuid"
)

// Change the local decision while acquisition of the native lock was
// pending. A check before waiting is not sufficient.
type interruptExclusion struct {
	base    exclusive
	dir     string
	after   int
	changed bool
}

func (x *interruptExclusion) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	x.after--
	if x.after == 0 {
		if err := federation.SuspendRemote(x.dir); err != nil {
			return err
		}
		x.changed = true
	}
	return x.base.WithStopped(ctx, a, fn)
}

func TestStoppedRouteRechecksAccessInsideNativeExclusion(t *testing.T) {
	for _, c := range []struct {
		step         string
		from         bool
		at           int
		source, dest string
	}{
		{"export", true, 1, "fenced", ""},
		{"prepare", false, 1, "fenced", ""},
		{"relinquish", true, 2, "fenced", "prepared"},
		{"accept", false, 2, "relinquished", "prepared"},
		{"confirm", true, 3, "relinquished", "owner"},
	} {
		t.Run(c.step, func(t *testing.T) {
			x := newRoute(t)
			intr := &interruptExclusion{after: c.at}
			if c.from {
				intr.base = exclusive{a: x.src.a}
				intr.dir = x.send.StateDir
				x.sending = intr
			} else {
				intr.base = exclusive{a: x.dst.a}
				intr.dir = x.receiveReview.StateDir
				x.receiving = intr
			}
			x.run(t, false)
			if !intr.changed {
				t.Fatal("test did not reach authorization boundary")
			}
			x.positions(t, c.source, c.dest)
			if c.dest == "" {
				if _, err := os.Lstat(x.dst.d.disk); !os.IsNotExist(err) {
					t.Fatal("unexpected installation")
				}
			}
		})
	}
}

func TestStoppedRouteRequiresBothApprovalsAndExactOffer(t *testing.T) {
	for _, why := range []string{"no-local", "no-remote", "other-review", "other-member", "other-host", "intent", "digest", "manifest", "size", "no-exclusion", "native-denied", "no-local-fence", "other-transaction"} {
		t.Run(why, func(t *testing.T) {
			x := newRoute(t)
			y := x
			r := &y.receiveReview
			switch why {
			case "no-local":
				y.send.Current = nil
			case "no-remote":
				r.Current = nil
			case "other-review":
				r.Access.Review = strings.Repeat("0", 64)
			case "other-member":
				r.Access.NodeID = uuid.NewString()
			case "other-host":
				r.StateDir = y.send.StateDir
			case "intent":
				y.target.Intent.Epoch++
			case "digest":
				r.Offer.Grant.Digest = strings.Repeat("b", 64)
			case "manifest":
				r.Offer.Manifest.SHA256 = strings.Repeat("c", 64)
			case "size":
				r.Offer.Manifest.Length -= 512
			case "no-exclusion":
				y.sending = nil
			case "native-denied":
				y.receiving = exclusive{x.dst.a, true}
			case "no-local-fence":
				y.owner = ledger(t)
				y.owner.Node = x.owner.Node
			case "other-transaction":
				r.Offer.Grant.Transaction = uuid.NewString()
			}
			if r.Current != nil {
				r.Current = approvedOffer(r.Offer)
			}
			n := y.run(t, false)
			x.positions(t, "fenced", "")
			if why != "native-denied" && n >= len(x.data)/2 {
				t.Fatal("disk sent before validation")
			}
			if _, err := os.Lstat(x.dst.d.disk); !os.IsNotExist(err) {
				t.Fatal("unexpected installation")
			}
		})
	}
}

func TestStoppedRouteDeadlineAndRoleSeparation(t *testing.T) {
	binding := bytes.Repeat([]byte{1}, 32)
	if bytes.Equal(stoppedProof(true, binding), stoppedProof(false, binding)) {
		t.Fatal("shared role")
	}
	for _, sender := range []bool{true, false} {
		p := stoppedProof(sender, binding)
		if privsep.HandshakeInput(p) || federation.SignableMessage(p) {
			t.Fatal("worker could request privileged signature")
		}
	}
	x := newRoute(t)
	for _, why := range []string{"unbounded", "expired", "cancelled", "silent-peer"} {
		t.Run(why, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			ctx := context.Background()
			switch why {
			case "expired", "cancelled", "silent-peer":
				duration := 40 * time.Millisecond
				if why == "expired" {
					duration = -time.Second
				}
				next, cancel := context.WithTimeout(ctx, duration)
				defer cancel()
				if why == "cancelled" {
					cancel()
				}
				ctx = next
			}
			if err := x.stopped().SendStopped(ctx, a, x.send, x.sending); err != ErrTransfer {
				t.Fatal("missing bounded channel")
			}
			if why == "silent-peer" && ctx.Err() == nil && time.Until(deadline(ctx)) > time.Millisecond {
				t.Fatal("deadline was not exercised")
			}
			x.positions(t, "fenced", "")
		})
	}
}

func deadline(ctx context.Context) time.Time { d, _ := ctx.Deadline(); return d }
