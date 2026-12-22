package vmguard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func TestLiveInspectionFollowsConfirmedHandover(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "dashboard")
	left, id := confirmLive(t, ctx, c.a, c.leftTask)
	right, other := confirmLive(t, ctx, c.b, c.rightTask)
	a, b := c.pair(t, ctx)
	if !a.Local(c.left, c.p.Intent.Source, c.p) || !b.Local(c.right, c.p.Intent.Destination, c.p) ||
		a.Local(c.right, c.p.Intent.Source, c.p) || b.Local(c.right, c.p.Intent.Source, c.p) ||
		a.Local(c.left, c.p.Intent.Destination, c.p) || a.Local(c.left, c.p.Intent.Source, migration.LiveProposal{}) {
		t.Fatal("mixed agreement roles or state directories")
	}
	as, err := a.InspectLive(ctx, c.leftTask, id)
	must(t, err)
	bs, err := b.InspectLive(ctx, c.rightTask, other)
	must(t, err)
	q := c.leftTask
	if !as.Matches(q.Task, q.Principal, c.p.Intent.Source, id, c.p, as.plan) ||
		as.Matches(c.rightTask.Task, q.Principal, c.p.Intent.Source, id, c.p, as.plan) ||
		as.Matches(q.Task, "", c.p.Intent.Source, id, c.p, as.plan) ||
		as.Matches(q.Task, q.Principal, c.p.Intent.Destination, id, c.p, as.plan) ||
		as.Matches(q.Task, q.Principal, c.p.Intent.Source, other, c.p, as.plan) ||
		as.Matches(q.Task, q.Principal, c.p.Intent.Source, id, migration.LiveProposal{}, as.plan) ||
		as.Matches(q.Task, q.Principal, c.p.Intent.Source, id, c.p, c.p.Intent) {
		t.Fatal("inspection detached from its private task")
	}
	never := func(ctx context.Context, r migration.LiveRecovery) error {
		t.Fatal("asked for native confirmation before a verified grant")
		return nil
	}
	for _, side := range []LiveInspection{{}, as, bs} {
		raw, err := json.Marshal(side)
		must(t, err)
		if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", side, side), c.p.Request) {
			t.Fatal("inspection exposed request")
		}
		if _, err := side.Read(ctx); err == nil || side.Verified(ctx, never) == nil {
			t.Fatal("invented prior receipt")
		}
	}
	if _, err := a.InspectLive(ctx, c.rightTask, other); err == nil {
		t.Fatal("receiver authorized sender")
	}
	src, err := a.ResumeLive(ctx, c.leftTask, id)
	must(t, err)
	dst, err := b.ResumeLive(ctx, c.rightTask, other)
	must(t, err)
	offer, err := src.Offer(ctx)
	must(t, err)
	offer = deliverLiveReply(t, ctx, src, dst, offer)
	slot, err := dst.Reserve(ctx, c.p.Intent.Source, offer)
	must(t, err)
	slot = deliverLiveReply(t, ctx, dst, src, slot)
	state, err := as.Read(ctx)
	must(t, err)
	if state.Offer != offer || state.DispatchRecorded {
		t.Fatal("changed source receipt")
	}
	state, err = bs.Read(ctx)
	must(t, err)
	if state.Slot != slot {
		t.Fatal("changed reservation")
	}
	receiver, err := c.d.disk.Registration.Guard(c.ledger, c.p.Intent.Workload, c.dst.read(t))
	must(t, err)
	owner := c.x.b.guard
	native, image := [32]byte{81}, [32]byte{92}
	var stream migration.LiveStream
	must(t, owner.StartLiveCopy(c.p.Intent.Destination, slot, verifiedReplica, func(v migration.LiveStream) error { stream = v; return nil }))
	must(t, receiver.AdmitIncoming(c.p.Intent.Source, stream, native, verifiedReplica))
	state, err = as.Read(ctx)
	must(t, err)
	if !state.DispatchRecorded || state.SourceExited || state.Offer != offer {
		t.Fatal("dispatch fact lost")
	}
	if err := owner.StartLiveCopy(c.p.Intent.Destination, slot, verifiedReplica, func(migration.LiveStream) error {
		t.Fatal("duplicate dispatch")
		return nil
	}); err == nil {
		t.Fatal("inspection reset dispatch")
	}
	paused, err := receiver.CommitPause(slot, native, image, verifiedReplica)
	must(t, err)
	paused = deliverLiveReply(t, ctx, dst, src, paused)
	c.x.exit(t)
	state, err = as.Read(ctx)
	must(t, err)
	if !state.SourceExited || as.Verified(ctx, never) == nil || bs.Verified(ctx, never) == nil {
		t.Fatal("exit treated as ownership")
	}
	grant, err := owner.RelinquishLive(c.p.Intent.Destination, paused, image, verifiedReplica)
	must(t, err)
	grant = deliverLiveReply(t, ctx, src, dst, grant)
	must(t, receiver.AcceptLive(c.p.Intent.Source, grant, native, verifiedReplica))
	must(t, receiver.ResumeLive(grant, native, verifiedReplica, verifiedReplica))
	if bs.Verified(ctx, never) == nil {
		t.Fatal("resume intent treated as running")
	}
	active, err := receiver.VerifyLiveRunning(grant, native, verifiedReplica)
	must(t, err)
	active = deliverLiveReply(t, ctx, dst, src, active)
	check := func(_ context.Context, r migration.LiveRecovery) error {
		if r.Running != active && (r.Grant != grant || !r.Confirmed) {
			return ErrTransfer
		}
		return nil
	}
	must(t, bs.Verified(ctx, check))
	if as.Verified(ctx, never) == nil {
		t.Fatal("unconfirmed source succeeded")
	}
	must(t, owner.ConfirmLive(c.p.Intent.Destination, active))
	must(t, as.Verified(ctx, check))
	for _, s := range []LiveInspection{as, bs} {
		if cancelled, err := s.Outcome(ctx, check); err != nil || cancelled {
			t.Fatal("lost verified handover")
		}
		if s.Verified(ctx, nil) == nil || s.Verified(ctx, func(context.Context, migration.LiveRecovery) error { return ErrTransfer }) == nil {
			t.Fatal("ignored missing or failed independent proof")
		}
	}
	if as.Verified(ctx, func(context.Context, migration.LiveRecovery) error { return left.Withdraw(id) }) == nil {
		t.Fatal("withdrew during observation")
	}
	must(t, right.Withdraw(other))
	for _, s := range []LiveInspection{as, bs} {
		state, err = s.Read(ctx)
		if err == nil || state != (migration.LiveRecovery{}) {
			t.Fatal("withdrawn inspection leaked receipt")
		}
	}
}
