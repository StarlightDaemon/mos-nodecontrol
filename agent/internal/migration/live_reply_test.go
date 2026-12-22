package migration

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
	"github.com/google/uuid"
)

func TestLiveReplyCancellationAndNewAttempt(t *testing.T) {
	for _, admitted := range []bool{false, true} {
		p := liveParticipants(t, "third")
		p.prepare(t)
		var err error
		if admitted {
			p.copy(t)
			_, err = p.d.CancelReceiver(p.slot, receiverProcess, diskOK, diskOK)
		} else {
			_, err = p.d.CancelIncoming(p.slot, diskOK)
		}
		must(t, err)
		deliver[LiveSlot](t, p, false)
		ack := deliver[LiveCancellation](t, p, true)
		if ack != deliver[LiveCancellation](t, p, true) {
			t.Fatal("changed cancellation")
		}
		must(t, p.s.CancelSending(p.plan.Destination, ack, diskOK))
		deliver[LiveCancellation](t, p, false)
		p.watching, err = p.s.WatchNative(sourceProcess)
		must(t, err)
		// A new reviewed request can have a different transaction at
		// the same epoch. The old slot must never be reused.
		p.plan.Transaction = uuid.NewString()
		p.left.Plan, p.right.Plan = p.plan, p.plan
		p.left.Request = uuid.NewString()
		p.right.Request = p.left.Request
		p.left.Current, p.right.Current = acceptLive(p.left), acceptLive(p.right)
		p.offer, err = p.watching.OfferLive(p.plan, diskOK)
		must(t, err)
		offered := deliver[LiveOffer](t, p, true)
		denied(t, p.s.CancelSending(p.plan.Destination, ack, diskOK))
		_, err = p.d.ReserveLive(p.plan.Source, offered, p.plan, diskOK)
		must(t, err)
		if p.slot == deliver[LiveSlot](t, p, true) {
			t.Fatal("reused slot")
		}
	}
}

func TestLiveReplyDeniesChangedAuthority(t *testing.T) {
	for _, what := range []string{"initiator", "plan", "request", "missing decision", "missing controller", "peer regranted", "third regranted", "controller suspended", "local lock", "permission during TLS", "wrong role", "wrong ledger", "wrong node", "expired offer"} {
		t.Run(what, func(t *testing.T) {
			p := liveParticipants(t, "third")
			p.prepare(t)
			switch what {
			case "initiator":
				p.right.Initiator = p.plan.Source
				p.right.Controller = federation.LinkAccess{}
				p.right.Current = acceptLive(p.right)
			case "plan":
				p.left.Plan.Review[1]++
				p.left.Current = acceptLive(p.left)
			case "request":
				p.left.Request = uuid.NewString()
				p.left.Current = acceptLive(p.left)
			case "missing decision":
				p.left.Current = nil
			case "missing controller":
				p.right.Controller = federation.LinkAccess{}
			case "peer regranted":
				must(t, federation.SetAccess(p.left.StateDir, p.left.Peer))
			case "third regranted":
				must(t, federation.SetAccess(p.right.StateDir, p.right.Controller))
			case "controller suspended":
				must(t, federation.SuspendRemote(p.right.StateDir))
			case "local lock":
				p.right.Current = func(context.Context, string, string, LivePlan) error { return errors.New("private reason") }
			case "permission during TLS":
				current, calls := p.left.Current, 0
				p.left.Current = func(ctx context.Context, request, actor string, plan LivePlan) error {
					calls++
					if calls == 2 {
						if err := federation.SetAccess(p.left.StateDir, p.left.Peer); err != nil {
							return err
						}
					}
					return current(ctx, request, actor, plan)
				}
			case "wrong role":
				p.left, p.right = p.right, p.left
			case "wrong ledger":
				p.d.binding = p.s.binding
			case "wrong node":
				p.left.StateDir = p.right.StateDir
			case "expired offer":
				current, calls := p.right.Current, 0
				p.right.Current = func(ctx context.Context, request, actor string, plan LivePlan) error {
					calls++
					if calls == 3 {
						if _, err := p.d.CancelIncoming(p.slot, diskOK); err != nil {
							return err
						}
					}
					return current(ctx, request, actor, plan)
				}
			}
			deliver[LiveSlot](t, p, false)
			refuseVMStart(t, p.s)
			refuseVMStart(t, p.d)
		})
	}
}

func TestLiveReplyCanonicalEncoding(t *testing.T) {
	p := runningPair(t)
	p.prepare(t)
	p.copy(t)
	p.pauseTarget(t)
	p.commit(t)
	for k, r := range map[replyKind]liveReceipt{
		replyOffer: p.offer.offered, replySlot: p.slot.r, replyPause: p.pause.paused,
		replyGrant: p.grant.granted, replyCancelled: p.slot.r, replyRunning: p.grant.granted,
	} {
		data, err := k.encode(r)
		must(t, err)
		if got, err := k.decode(p.plan, data); err != nil || got != r {
			t.Fatal("lost message", k)
		}
		if bytes.Contains(data, []byte(p.plan.Workload)) || bytes.Contains(data, []byte(p.plan.Source)) {
			t.Fatal("sent redundant plan")
		}
		dup := append([]byte(`{"Kind":1,`), data[1:]...)
		for _, bad := range [][]byte{nil, data[1:], append(bytes.Clone(data), ' '), dup, bytes.Repeat([]byte(" "), replyLimit+1),
			bytes.Replace(data, []byte(r.Session), []byte("other"), 1), append(bytes.Clone(data), data...)} {
			if got, err := k.decode(p.plan, bad); err != ErrAuthority || got != (liveReceipt{}) {
				t.Fatal("ambiguous receipt", k)
			}
		}
		for candidate := replyOffer; candidate <= replyCancelled; candidate++ {
			if candidate != k {
				if _, err := candidate.decode(p.plan, data); err == nil {
					t.Fatal("accepted another reply type")
				}
			}
		}
		if k != replyGrant && k != replyRunning {
			if _, err := k.encode(p.grant.granted); err == nil {
				t.Fatal("sent extra field")
			}
		}
	}
}

func TestLiveReplyRejectsStoppedChannel(t *testing.T) {
	p := liveParticipants(t, "source")
	p.prepare(t)
	a, b := net.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- SendLiveReply[LiveOffer](ctx, a, p.s, p.left) }()
	other := vmchannel.Binding{StateDir: p.right.StateDir, Access: p.right.Peer, Source: p.plan.Source, Destination: p.plan.Destination, Current: func(context.Context) error { return nil }}
	opened := false
	err := other.Stopped(ctx, b, false, []byte("unrelated"), func(*tls.Conn) error { opened = true; return nil })
	if sent := <-result; err == nil || sent != ErrAuthority || opened || ctx.Err() != nil {
		t.Fatal("protocol mismatch not rejected")
	}
	p.inspect(t, liveSending, liveIncoming)
}

func TestLiveReplyLostAckAndDirectReturn(t *testing.T) {
	p := liveParticipants(t, "third")
	p.prepare(t)
	p.copy(t)
	p.pauseTarget(t)
	must(t, p.watching.RecordExit(diskOK))
	var err error
	p.grant, err = p.s.RelinquishLive(p.plan.Destination, p.pause, checkpoint, diskOK)
	must(t, err)

	// Let the original grant reach the other process. Lose the transport
	// before the reply can be acknowledged. No permission changes here.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a, b := net.Pipe()
	before := p.right
	calls := 0
	p.right.Current = func(ctx context.Context, request, actor string, plan LivePlan) error {
		calls++
		if calls == 4 {
			_ = b.Close()
		}
		return before.Current(ctx, request, actor, plan)
	}
	done := make(chan error, 1)
	go func() { done <- SendLiveReply[LiveGrant](ctx, a, p.s, p.left) }()
	reply, err := ReceiveLiveReply[LiveGrant](ctx, b, p.d, p.right)
	if sent := <-done; calls != 4 || reply != (LiveGrant{}) || sent != ErrAuthority || err != ErrAuthority {
		t.Fatal("lost ack granted authority")
	}
	p.inspect(t, liveSent, livePaused)
	p.right = before
	p.s, p.d = testVM(t, p.s.ledger, p.plan.Workload, 1), testVM(t, p.d.ledger, p.plan.Workload, 2)
	grant := deliver[LiveGrant](t, p, true)
	if grant != p.grant {
		t.Fatal("reissued grant")
	}
	must(t, p.d.AcceptLive(p.plan.Source, grant, receiverProcess, diskOK))
	must(t, p.d.ResumeLive(grant, receiverProcess, diskOK, diskOK))
	p.running, err = p.d.VerifyLiveRunning(grant, receiverProcess, diskOK)
	must(t, err)
	running := deliver[LiveRunning](t, p, true)
	plan, offer, watch := returnOffer(t, p.livePair)
	back := &participants{&livePair{s: p.d, d: testVM(t, p.s.ledger, p.plan.Workload, 3), plan: plan, offer: offer, watching: watch}, p.right, p.left}
	back.left.Request = uuid.NewString()
	back.right.Request = back.left.Request
	back.left.Plan, back.right.Plan = plan, plan
	back.left.Current, back.right.Current = acceptLive(back.left), acceptLive(back.right)
	deliver[LiveOffer](t, back, false)
	must(t, p.s.ConfirmLive(p.plan.Destination, running))
	original := back.d
	back.d = p.s
	deliver[LiveOffer](t, back, false)
	back.d = original
	incoming := deliver[LiveOffer](t, back, true)
	back.slot, err = back.d.ReserveLiveReturn(p.s, running, plan.Source, incoming, plan, diskOK)
	must(t, err)
	if deliver[LiveSlot](t, back, true) != back.slot {
		t.Fatal("wrong return slot")
	}
	refuseVMStart(t, back.s)
	refuseVMStart(t, back.d)
}

func TestLiveReplyDeadline(t *testing.T) {
	p := liveParticipants(t, "destination")
	p.prepare(t)
	for _, bounded := range []bool{false, true} {
		a, b := net.Pipe()
		ctx := context.Background()
		if bounded {
			timed, cancel := context.WithTimeout(ctx, 65*time.Millisecond)
			defer cancel()
			ctx = timed
		}
		if err := SendLiveReply[LiveOffer](ctx, a, p.s, p.left); err != ErrAuthority {
			t.Fatal("unbounded exchange")
		}
		if err := b.SetDeadline(time.Now()); err == nil {
			t.Fatal("connection left open")
		}
		b.Close()
	}
	p.inspect(t, liveSending, liveIncoming)
}
