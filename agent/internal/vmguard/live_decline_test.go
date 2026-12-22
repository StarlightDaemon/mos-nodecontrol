package vmguard

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func TestLiveDeclineCheckedAtBothHosts(t *testing.T) {
	for _, change := range []string{"lost-reply", "withdraw-receiver", "withdraw-sender", "changed-host", "source-exit"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, "dashboard")
			lt, id := confirmLive(t, ctx, c.a, c.leftTask)
			rt, other := confirmLive(t, ctx, c.b, c.rightTask)
			left, right := c.pair(t, ctx)
			src, err := left.ResumeLive(ctx, c.leftTask, id)
			must(t, err)
			dst, err := right.ResumeLive(ctx, c.rightTask, other)
			must(t, err)
			a, err := src.Channel(ctx)
			must(t, err)
			b, err := dst.Channel(ctx)
			must(t, err)
			offer, err := src.Offer(ctx)
			must(t, err)
			target, err := c.d.disk.Registration.Guard(c.ledger, a.Plan.Workload, c.dst.read(t))
			must(t, err)
			done := make(chan error, 1)
			l, r := net.Pipe()
			go func() { done <- migration.SendLiveReply[migration.LiveOffer](ctx, l, c.x.b.guard, a) }()
			received, err := migration.ReceiveLiveReply[migration.LiveOffer](ctx, r, target, b)
			sent := <-done
			must(t, err)
			must(t, sent)
			if received != offer {
				t.Fatal("changed offer")
			}
			if _, err := src.Decline(ctx, a.Plan.Source, received); err == nil {
				t.Fatal("sender spoke for receiver")
			}
			if _, err := dst.Decline(ctx, a.Plan.Destination, received); err == nil {
				t.Fatal("wrong source")
			}
			if change == "withdraw-receiver" {
				must(t, rt.Withdraw(other))
			}
			reply, err := dst.Decline(ctx, a.Plan.Source, received)
			if change == "withdraw-receiver" {
				if err == nil || reply != (migration.LiveCancellation{}) {
					t.Fatal("lost local permission")
				}
				if _, err := target.RecoverLive(a.Plan); err == nil {
					t.Fatal("changed destination")
				}
				return
			}
			must(t, err)
			if _, err := dst.Reserve(ctx, a.Plan.Source, received); err == nil {
				t.Fatal("reopened declined session")
			}
			if _, err := target.ReserveStart(); err == nil {
				t.Fatal("started declined VM")
			}
			// Lose the local result and recover only the durable reply.
			_, after := c.pair(t, ctx)
			inspection, err := after.InspectLive(ctx, c.rightTask, other)
			must(t, err)
			state, err := inspection.Read(ctx)
			must(t, err)
			if state.Cancellation != reply || state.Slot != (migration.LiveSlot{}) {
				t.Fatal("lost durable refusal")
			}
			check := func(x LiveInspection, sender bool) {
				t.Helper()
				calls := 0
				observe := func(_ context.Context, s migration.LiveRecovery) error {
					calls++
					if s.SourceKept != sender || s.Cancellation != reply || s.SourceExited {
						t.Fatal("unexpected observation")
					}
					return nil
				}
				other := x
				other.source = !sender
				if x.Verified(ctx, observe) == nil || x.VerifiedCancellation(ctx, migration.LiveCancellation{}, observe) == nil ||
					x.VerifiedCancellation(ctx, reply, nil) == nil || other.VerifiedCancellation(ctx, reply, observe) == nil || calls != 0 {
					t.Fatal("confused cancelled and successful operation or host")
				}
				if x.VerifiedCancellation(ctx, reply, func(context.Context, migration.LiveRecovery) error { return ErrTransfer }) == nil {
					t.Fatal("ignored failed independent observation")
				}
				must(t, x.VerifiedCancellation(ctx, reply, observe))
				if calls != 1 {
					t.Fatal("missing independent observation")
				}
				if cancelled, err := x.Outcome(ctx, observe); err != nil || !cancelled || calls != 2 {
					t.Fatal("lost verified cancellation")
				}
			}
			check(inspection, false)
			l, r = net.Pipe()
			go func() { done <- migration.SendLiveReply[migration.LiveCancellation](ctx, r, target, b) }()
			ack, err := migration.ReceiveLiveReply[migration.LiveCancellation](ctx, l, c.x.b.guard, a)
			sent = <-done
			must(t, err)
			must(t, sent)
			if ack != reply {
				t.Fatal("wrong cancellation")
			}
			if dst.CancelOffer(ctx, a.Plan.Destination, ack) == nil || src.CancelOffer(ctx, a.Plan.Source, ack) == nil {
				t.Fatal("wrong role or endpoint")
			}
			switch change {
			case "withdraw-sender":
				must(t, lt.Withdraw(id))
			case "changed-host":
				src.sender.host.identity = func(int, uint32, uint32) (uint64, error) { return 5111, nil }
			case "source-exit":
				c.x.exit(t)
			}
			err = src.CancelOffer(ctx, a.Plan.Destination, ack)
			if change == "lost-reply" {
				must(t, err)
				fresh, _ := c.pair(t, ctx)
				source, err := fresh.InspectLive(ctx, c.leftTask, id)
				must(t, err)
				check(source, true)
				if src.CancelOffer(ctx, a.Plan.Destination, ack) == nil {
					t.Fatal("reapplied cancellation")
				}
				if _, err := src.Offer(ctx); err == nil {
					t.Fatal("reused original approval")
				}
				if source.VerifiedCancellation(ctx, ack, func(context.Context, migration.LiveRecovery) error {
					c.x.exit(t)
					return nil
				}) == nil {
					t.Fatal("exit during observation")
				}
				if source.VerifiedCancellation(ctx, ack, func(context.Context, migration.LiveRecovery) error { return nil }) == nil {
					t.Fatal("exited source")
				}
			} else {
				if err == nil {
					t.Fatal("unverified source")
				}
				state, err := c.x.b.guard.RecoverLive(a.Plan)
				must(t, err)
				if state.Offer != offer || state.DispatchRecorded {
					t.Fatal("source left unresolved offer")
				}
			}
			if _, err := c.x.b.guard.ReserveStart(); err == nil {
				t.Fatal("second source start")
			}
		})
	}
}
