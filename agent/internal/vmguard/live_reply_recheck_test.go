package vmguard

import (
	"context"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// Trigger a real permission change after transport acknowledgement
// but before the wrapper can release the received receipt.
type liveClosingWire struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (w *liveClosingWire) Close() error {
	w.once.Do(w.onClose)
	return w.Conn.Close()
}

func TestLiveReplyRequiresCurrentLocalDecision(t *testing.T) {
	for _, change := range []string{"temporary", "withdraw-source", "withdraw-target", "after-ack", "changed-directory", "wrong-kind", "wrong-direction", "no-deadline", "revoked-controller", "lost-worker"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, "dashboard")
			from, id := confirmLive(t, ctx, c.a, c.leftTask)
			to, key := confirmLive(t, ctx, c.b, c.rightTask)
			src, err := c.a.ResumeLive(ctx, c.leftTask, id)
			must(t, err)
			worker, stop := context.WithCancel(ctx)
			defer stop()
			dst, err := c.b.ResumeLive(ctx, c.rightTask, key)
			must(t, err)
			offer, err := src.Offer(ctx)
			must(t, err)
			l, r := net.Pipe()
			withdrawn := make(chan error, 1)
			switch change {
			case "temporary":
				dst, err = c.b.Authorize(ctx, src.channel.Plan, allowReview)
				must(t, err)
			case "withdraw-source":
				must(t, from.Withdraw(id))
			case "withdraw-target":
				must(t, to.Withdraw(key))
			case "after-ack":
				r = &liveClosingWire{Conn: r, onClose: func() { withdrawn <- to.Withdraw(key) }}
			case "changed-directory":
				dir := to.store.dir
				must(t, os.Rename(dir, dir+".old"))
				must(t, os.Mkdir(dir, 0700))
				defer func() { must(t, os.Remove(dir)); must(t, os.Rename(dir+".old", dir)) }()
			case "wrong-direction":
				src, dst = dst, src
			case "no-deadline":
				worker = context.WithoutCancel(ctx)
			case "revoked-controller":
				withdrawLive(t, c.right, c.p.Initiator)
			case "lost-worker":
				stop()
			}
			done := make(chan error, 1)
			go func() {
				if change == "wrong-kind" {
					done <- SendLiveReply[migration.LiveGrant](ctx, l, src)
					return
				}
				done <- SendLiveReply[migration.LiveOffer](ctx, l, src)
			}()
			reply, err := ReceiveLiveReply[migration.LiveOffer](worker, r, dst)
			sent := <-done
			if err != ErrTransfer || reply != (migration.LiveOffer{}) {
				t.Fatal("released unverified offer")
			}
			if change == "after-ack" {
				select {
				case err := <-withdrawn:
					must(t, err)
				default:
					t.Fatal("did not close after receipt")
				}
				must(t, sent)
			} else if sent != ErrTransfer {
				t.Fatal("accepted failed exchange")
			}
			plan, err := c.order.Plan()
			must(t, err)
			state, err := c.x.b.guard.RecoverLive(plan)
			must(t, err)
			if state.Offer != offer || state.DispatchRecorded || state.SourceExited {
				t.Fatal("exchange changed the original run")
			}
		})
	}
}
