package migration

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestLiveReplyTypesAreDistinct(t *testing.T) {
	for _, first := range []any{LiveOffer{}, LiveSlot{}, LiveStream{}, LivePause{}, LiveGrant{}, LiveRunning{}, LiveCancellation{}} {
		for _, second := range []any{LiveOffer{}, LiveSlot{}, LiveStream{}, LivePause{}, LiveGrant{}, LiveRunning{}, LiveCancellation{}} {
			a, b := reflect.TypeOf(first), reflect.TypeOf(second)
			if a != b && a.ConvertibleTo(b) {
				t.Errorf("%s convertible to %s", a.Name(), b.Name())
			}
		}
	}
}

func TestLiveDeclineBeforeAdmission(t *testing.T) {
	x := runningPair(t)
	o := x.review(t, proposalFor(x.plan))
	var err error
	x.offer, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
	must(t, err)
	decline := func(who string, host [32]byte, check func() error) (LiveCancellation, error) {
		return x.d.DeclineReviewed(who, x.offer, o, x.plan, host, VMGuard{}, LiveRunning{}, check)
	}
	_, err = decline(x.plan.Destination, targetQualification, diskOK)
	denied(t, err)
	_, err = decline(x.plan.Source, sourceQualification, diskOK)
	denied(t, err)
	_, err = decline(x.plan.Source, targetQualification, notReady)
	denied(t, err)
	ack, err := decline(x.plan.Source, targetQualification, diskOK)
	must(t, err)
	if ack == (LiveCancellation{}) {
		t.Fatal("empty cancellation")
	}
	s, d := x.inspect(t, liveSending, liveCancelled)
	if s.DispatchRecorded || d.Slot != (LiveSlot{}) || d.Cancellation != ack {
		t.Fatal("decline offered a usable slot")
	}
	if _, err = x.d.outbox(x.plan, replySlot); err == nil {
		t.Fatal("slot from declined order")
	}
	if _, err = x.d.outbox(x.plan, replyCancelled); err != nil {
		t.Fatal("lost cancellation reply")
	}
	refuseVMStart(t, x.d)
	_, err = decline(x.plan.Source, targetQualification, diskOK)
	denied(t, err)
	_, err = x.d.ReserveReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
	denied(t, err)
	now, err := x.s.WatchNative(sourceProcess)
	must(t, err)
	cancel := func(w VMWatch, host [32]byte, check func() error) error {
		return w.CancelReviewed(x.plan.Destination, ack, o, x.plan, host, check)
	}
	denied(t, cancel(x.watching, sourceQualification, diskOK))
	denied(t, cancel(now, targetQualification, diskOK))
	denied(t, cancel(now, sourceQualification, notReady))
	denied(t, now.CancelReviewed(x.plan.Source, ack, o, x.plan, sourceQualification, diskOK))
	other := o
	other.To[0]++
	denied(t, now.CancelReviewed(x.plan.Destination, ack, other, x.plan, sourceQualification, diskOK))
	x.inspect(t, liveSending, liveCancelled)
	must(t, cancel(now, sourceQualification, diskOK))
	denied(t, cancel(now, sourceQualification, diskOK))
	state, err := x.s.RecoverLive(x.plan)
	must(t, err)
	if state.Cancellation != ack || !state.SourceKept || state.SourceExited || state.DispatchRecorded {
		t.Fatal("lost evidence that the original run was retained")
	}
	if _, err = x.s.outbox(x.plan, replyCancelled); err == nil {
		t.Fatal("sender issued a destination cancellation")
	}
	record, err := x.s.ledger.readRecord(x.s.id)
	must(t, err)
	for i, change := range []func(*authority){
		func(a *authority) { a.Live.Declined = false },
		func(a *authority) { a.Live.Watch = 0 },
		func(a *authority) { a.Live.Confirmed = true },
		func(a *authority) { a.Live.Receipt.Slot = "" },
		func(a *authority) { a.Live.Receipt.Plan.DestinationEncrypted = true },
		func(a *authority) { a.VMRevision++ },
		func(a *authority) { a.VMExited = true },
		func(a *authority) { a.VMAdmitted = false },
		func(a *authority) { a.Phase = liveCancelled },
	} {
		bad := record
		change(&bad)
		if bad.validFor(record.Node, record.Workload) {
			t.Fatalf("accepted changed cancellation %d", i)
		}
	}
	refuseVMStart(t, x.s)
	want, err := x.s.WatchNative(sourceProcess)
	must(t, err)
	if want.run.Attempt != x.watching.run.Attempt || want.run.Epoch != x.watching.run.Epoch {
		t.Fatal("new source execution")
	}
	_, err = want.OfferReviewed(o, x.plan, sourceQualification, diskOK)
	denied(t, err)
	must(t, x.watching.RecordExit(diskOK))
	state, err = x.s.RecoverLive(x.plan)
	must(t, err)
	if state.SourceKept || !state.SourceExited || state.Cancellation != ack {
		t.Fatal("reported a running source after exit")
	}
	stop, err := x.s.StoppedCandidate()
	must(t, err)
	must(t, x.s.FinishRun(stop, func(VMRun) error { return nil }))
	_, err = x.s.RecoverLive(x.plan)
	denied(t, err)
}

func TestLiveDeclineRequiresNewReviewAfterRestart(t *testing.T) {
	for _, mode := range []string{"direct", "upgrade", "protected"} {
		t.Run(mode, func(t *testing.T) {
			x := runningPair(t)
			p := proposalFor(x.plan)
			p.Intent.SourceEncrypted = mode == "protected"
			p.Intent.DestinationEncrypted = mode != "direct"
			old := x.review(t, p)
			plan := x.plan
			offer, err := x.watching.OfferReviewed(old, plan, sourceQualification, diskOK)
			must(t, err)
			cancel, err := x.d.DeclineReviewed(plan.Source, offer, old, plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			must(t, err)
			w, err := x.s.WatchNative(sourceProcess)
			must(t, err)
			other := cancel
			other.cancelled.Session = uuid.NewString()
			denied(t, w.CancelReviewed(plan.Destination, other, old, plan, sourceQualification, diskOK))
			must(t, w.CancelReviewed(plan.Destination, cancel, old, plan, sourceQualification, diskOK))
			x.watching, err = x.s.WatchNative(sourceProcess)
			must(t, err)
			_, err = x.watching.OfferReviewed(old, plan, sourceQualification, diskOK)
			denied(t, err)
			for _, v := range []VMGuard{x.s, x.d} {
				a, err := v.ledger.readRecord(v.id)
				must(t, err)
				if a.Version != plan.recordVersion() {
					t.Fatal("lost storage choice")
				}
			}
			p.Request, p.Intent.Transaction = uuid.NewString(), uuid.NewString()
			next := x.review(t, p)
			if next.From == old.From || next.To == old.To {
				t.Fatal("reused approval")
			}
			fresh, err := x.watching.OfferReviewed(next, x.plan, sourceQualification, diskOK)
			must(t, err)
			_, err = x.s.RecoverLive(plan)
			denied(t, err)
			w, err = x.s.WatchNative(sourceProcess)
			must(t, err)
			denied(t, w.CancelReviewed(plan.Destination, cancel, old, plan, sourceQualification, diskOK))
			_, err = x.d.ReserveReviewed(plan.Source, fresh, next, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			must(t, err)
			_, err = x.d.RecoverLive(plan)
			denied(t, err)
		})
	}
}

func TestLiveDeclineRefusesExistingReservationAndDispatch(t *testing.T) {
	for _, stage := range []string{"reserved", "dispatched", "admitted", "exited"} {
		t.Run(stage, func(t *testing.T) {
			x := runningPair(t)
			o := x.review(t, proposalFor(x.plan))
			var err error
			x.offer, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
			must(t, err)
			x.slot, err = x.d.ReserveReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			must(t, err)
			if stage == "dispatched" || stage == "admitted" {
				must(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, func(stream LiveStream) error { x.stream = stream; return nil }))
			}
			if stage == "admitted" {
				must(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
			}
			w, err := x.s.WatchNative(sourceProcess)
			must(t, err)
			if stage == "exited" {
				must(t, w.RecordExit(diskOK))
			}
			_, err = x.d.DeclineReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			denied(t, err)
			if stage == "admitted" {
				x.inspect(t, liveSending, liveReceiving)
				if _, err = x.d.CancelIncoming(x.slot, diskOK); err == nil {
					t.Fatal("lost exit requirement")
				}
				return
			}
			ack, err := x.d.CancelIncoming(x.slot, diskOK)
			must(t, err)
			err = w.CancelReviewed(x.plan.Destination, ack, o, x.plan, sourceQualification, diskOK)
			if stage == "reserved" {
				must(t, err)
			} else {
				denied(t, err)
			}
		})
	}
}

func TestLiveDeclineAndReservationMutuallyExclusive(t *testing.T) {
	for i := 0; i < 8; i++ {
		x := runningPair(t)
		o := x.review(t, proposalFor(x.plan))
		var err error
		x.offer, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
		must(t, err)
		gate := make(chan struct{})
		reserved, declined := make(chan error, 1), make(chan error, 1)
		go func() {
			<-gate
			_, err := x.d.ReserveReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			reserved <- err
		}()
		go func() {
			<-gate
			_, err := x.d.DeclineReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			declined <- err
		}()
		close(gate)
		yes, no := <-reserved, <-declined
		if (yes == nil) == (no == nil) {
			t.Fatal("expected one durable outcome")
		}
		state, err := x.d.RecoverLive(x.plan)
		must(t, err)
		if (state.Slot != (LiveSlot{})) != (yes == nil) || (state.Cancellation != (LiveCancellation{})) != (no == nil) {
			t.Fatal("competing decisions")
		}
		refuseVMStart(t, x.s)
		refuseVMStart(t, x.d)
	}
}

func TestLiveDeclineDirectReturnRetainsOriginalDisk(t *testing.T) {
	x := activatedLive(t)
	must(t, x.s.ConfirmLive(x.plan.Destination, x.running))
	p := proposalFor(x.plan)
	p.Intent.Transaction = uuid.NewString()
	p.Intent.Source, p.Intent.Destination = x.plan.Destination, x.plan.Source
	p.Intent.Epoch++
	p.Intent.Previous = x.running.Previous()
	watch, err := x.d.WatchNative(receiverProcess)
	must(t, err)
	incoming := testVM(t, x.s.ledger, p.Intent.Workload, 3)
	alternate := testVM(t, x.s.ledger, p.Intent.Workload, 4)
	from, err := watch.MeasureLiveSource(p, sourceQualification, diskOK)
	must(t, err)
	to, err := incoming.MeasureLiveReplica(p, targetQualification, x.s, x.running, diskOK)
	must(t, err)
	order := LiveOrder{p, from, to}
	approved, err := order.Plan()
	must(t, err)
	offer, err := watch.OfferReviewed(order, approved, sourceQualification, diskOK)
	must(t, err)
	decline := func(target, retained VMGuard) (LiveCancellation, error) {
		return target.DeclineReviewed(p.Intent.Source, offer, order, approved, targetQualification, retained, x.running, diskOK)
	}
	_, err = decline(alternate, x.s)
	denied(t, err)
	_, err = decline(incoming, alternate)
	denied(t, err)
	_, err = decline(x.s, x.s)
	denied(t, err)
	reply, err := decline(incoming, x.s)
	must(t, err)
	watch, err = x.d.WatchNative(receiverProcess)
	must(t, err)
	must(t, watch.CancelReviewed(approved.Destination, reply, order, approved, sourceQualification, diskOK))
	origin, err := x.d.RecoverLive(x.plan)
	must(t, err)
	cancelled, err := x.d.RecoverLive(approved)
	must(t, err)
	if origin.Running != x.running || cancelled.Cancellation != reply || !cancelled.SourceKept {
		t.Fatal("lost prior arrival or cancellation")
	}
	refuseVMStart(t, x.s)
	refuseVMStart(t, incoming)
	refuseVMStart(t, x.d)
	// A new measurement still requires the same retained registration.
	p.Request = uuid.NewString()
	p.Intent.Transaction = uuid.NewString()
	_, err = incoming.MeasureLiveReplica(p, targetQualification, alternate, x.running, diskOK)
	denied(t, err)
	next, err := incoming.MeasureLiveReplica(p, targetQualification, x.s, x.running, diskOK)
	must(t, err)
	if next == to {
		t.Fatal("reused placement")
	}
}
