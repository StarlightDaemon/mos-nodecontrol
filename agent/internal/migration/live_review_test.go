package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

var sourceQualification = [32]byte{61}
var targetQualification = [32]byte{62}

func proposalFor(plan LivePlan) LiveProposal {
	plan.Review = [32]byte{}
	return LiveProposal{Request: uuid.NewString(), Initiator: uuid.NewString(), Intent: plan}
}

func (x *livePair) review(t *testing.T, p LiveProposal) LiveOrder {
	t.Helper()
	s, err := x.watching.MeasureLiveSource(p, sourceQualification, diskOK)
	must(t, err)
	d, err := x.d.MeasureLiveReplica(p, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
	must(t, err)
	o := LiveOrder{Proposal: p, From: s, To: d}
	x.plan, err = o.Plan()
	must(t, err)
	return o
}

func TestLiveReviewIndependentMeasurementsAndRecovery(t *testing.T) {
	for _, actor := range []string{"source", "destination", "controller"} {
		t.Run(actor, func(t *testing.T) {
			x := runningPair(t)
			p := proposalFor(x.plan)
			if actor == "source" {
				p.Initiator = p.Intent.Source
			} else if actor == "destination" {
				p.Initiator = p.Intent.Destination
			}
			p.Intent.DestinationEncrypted = true
			p.Intent.SourceEncrypted = actor == "controller"
			owner, err := x.s.ledger.readRecord(x.s.id)
			must(t, err)
			o := x.review(t, p)
			if again := x.review(t, p); again != o {
				t.Fatal("measurements are unstable")
			}
			if after, err := x.s.ledger.readRecord(x.s.id); err != nil || owner != after {
				t.Fatal("review changed the owner")
			}
			if _, err := x.d.ledger.readRecord(x.d.id); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("measurement enrolled the replica")
			}
			for _, v := range []any{p, o} {
				b, err := json.Marshal(v)
				must(t, err)
				if string(b) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", v, v), p.Request) {
					t.Fatal("review leaked")
				}
			}
			x.offer, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
			must(t, err)
			_, err = x.watching.MeasureLiveSource(p, sourceQualification, diskOK)
			denied(t, err)
			reserve := func() (LiveSlot, error) {
				return x.d.ReserveReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			}
			x.slot, err = reserve()
			must(t, err)
			_, err = reserve()
			denied(t, err)
			_, err = x.d.MeasureLiveReplica(p, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
			denied(t, err)
			a, b := x.inspect(t, liveSending, liveIncoming)
			if a.Offer != x.offer || b.Slot != x.slot {
				t.Fatal("lost reviewed replies")
			}
			x.copy(t)
			x.pauseTarget(t)
			x.commit(t)
			must(t, x.d.ResumeLive(x.grant, receiverProcess, diskOK, diskOK))
			x.running, err = x.d.VerifyLiveRunning(x.grant, receiverProcess, diskOK)
			must(t, err)
			must(t, x.s.ConfirmLive(x.plan.Destination, x.running))
		})
	}
}

func TestLiveReviewRejectsDifferentIntentOrDisk(t *testing.T) {
	x := runningPair(t)
	p := proposalFor(x.plan)
	for _, bad := range []LiveProposal{{Request: p.Request, Intent: p.Intent}, {Initiator: p.Initiator, Intent: p.Intent}, {p.Request, p.Initiator, x.plan}} {
		_, err := bad.Digest()
		denied(t, err)
		_, err = x.watching.MeasureLiveSource(bad, sourceQualification, diskOK)
		denied(t, err)
		_, err = x.d.MeasureLiveReplica(bad, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
		denied(t, err)
	}
	_, err := x.watching.MeasureLiveSource(p, [32]byte{}, diskOK)
	denied(t, err)
	_, err = x.d.MeasureLiveReplica(p, [32]byte{}, VMGuard{}, LiveRunning{}, diskOK)
	denied(t, err)
	_, err = x.s.MeasureLiveReplica(p, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
	denied(t, err)
	next := p
	next.Intent.Epoch++
	_, err = x.watching.MeasureLiveSource(next, sourceQualification, diskOK)
	denied(t, err)
	o := x.review(t, p)
	for _, edit := range []func(*LiveOrder){
		func(a *LiveOrder) { a.Proposal.Request = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Initiator = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Intent.Transaction = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Intent.Workload = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Intent.Source = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Intent.Destination = uuid.NewString() },
		func(a *LiveOrder) { a.Proposal.Intent.Epoch++ },
		func(a *LiveOrder) { a.Proposal.Intent.Layout[1]++ },
		func(a *LiveOrder) { a.Proposal.Intent.Bytes += 512 },
		func(a *LiveOrder) { a.Proposal.Intent.DestinationEncrypted = true },
		func(a *LiveOrder) { a.Proposal.Intent.SourceEncrypted = true },
		func(a *LiveOrder) { a.Proposal.Intent.Review = x.plan.Review },
		func(a *LiveOrder) { a.From, a.To = a.To, a.From },
		func(a *LiveOrder) { a.From = a.To },
		func(a *LiveOrder) { a.To = [32]byte{} },
	} {
		bad := o
		edit(&bad)
		if got, err := bad.Plan(); err == nil && got == x.plan {
			t.Fatal("approved a different review")
		}
		_, err := x.watching.OfferReviewed(bad, x.plan, sourceQualification, diskOK)
		denied(t, err)
	}
	for _, fail := range []func() error{nil, notReady} {
		_, err := x.watching.MeasureLiveSource(p, sourceQualification, fail)
		denied(t, err)
		_, err = x.d.MeasureLiveReplica(p, targetQualification, VMGuard{}, LiveRunning{}, fail)
		denied(t, err)
		_, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, fail)
		denied(t, err)
	}
	_, err = x.watching.OfferReviewed(o, x.plan, targetQualification, diskOK)
	denied(t, err)
	offer, err := x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
	must(t, err)
	for _, alt := range []struct {
		v      VMGuard
		host   [32]byte
		source string
		check  func() error
	}{
		{testVM(t, x.d.ledger, x.d.id, 3), targetQualification, x.plan.Source, diskOK},
		{x.d, sourceQualification, x.plan.Source, diskOK},
		{x.d, targetQualification, x.plan.Destination, diskOK},
		{x.d, targetQualification, x.plan.Source, notReady},
	} {
		_, err = alt.v.ReserveReviewed(alt.source, offer, o, x.plan, alt.host, VMGuard{}, LiveRunning{}, alt.check)
		denied(t, err)
	}
	if _, err := x.d.ledger.readRecord(x.d.id); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed review changed ownership")
	}
}

func TestLiveReviewExpiresOnNewAttemptOrCancelledCopy(t *testing.T) {
	for _, change := range []string{"cancel", "restart"} {
		t.Run(change, func(t *testing.T) {
			x := runningPair(t)
			p := proposalFor(x.plan)
			o := x.review(t, p)
			if change == "cancel" {
				x.prepare(t)
				cancel, err := x.d.CancelIncoming(x.slot, diskOK)
				must(t, err)
				must(t, x.s.CancelSending(x.plan.Destination, cancel, diskOK))
				_, err = x.d.ReserveReviewed(x.plan.Source, x.offer, o, x.plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
				denied(t, err)
			} else {
				must(t, x.watching.RecordExit(diskOK))
				run, err := x.s.StoppedCandidate()
				must(t, err)
				must(t, x.s.FinishRun(run, func(VMRun) error { return nil }))
				must(t, x.s.PrepareNative(sourceProcess, diskOK))
				must(t, x.s.AdmitNative(sourceProcess, diskOK))
			}
			_, err := x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
			denied(t, err)
			x.watching, err = x.s.WatchNative(sourceProcess)
			must(t, err)
			_, err = x.watching.OfferReviewed(o, x.plan, sourceQualification, diskOK)
			denied(t, err)
			now := x.review(t, p)
			if now.From == o.From || change == "cancel" && now.To == o.To {
				t.Fatal("old review survived the transition")
			}
			if change == "cancel" {
				// Even a fresh source and session cannot reuse a stale target.
				now.To = o.To
				plan, err := now.Plan()
				must(t, err)
				fresh, err := x.watching.OfferReviewed(now, plan, sourceQualification, diskOK)
				must(t, err)
				_, err = x.d.ReserveReviewed(plan.Source, fresh, now, plan, targetQualification, VMGuard{}, LiveRunning{}, diskOK)
				denied(t, err)
			}
		})
	}
}

func TestLiveReviewRequiresConfirmedReturnAndRetainedDisk(t *testing.T) {
	x := activatedLive(t)
	p := proposalFor(x.plan)
	p.Intent.Transaction = uuid.NewString()
	p.Intent.Source, p.Intent.Destination = x.plan.Destination, x.plan.Source
	p.Intent.Epoch++
	watch, err := x.d.WatchNative(receiverProcess)
	must(t, err)
	_, err = watch.MeasureLiveSource(p, sourceQualification, diskOK)
	denied(t, err)
	p.Intent.Previous = x.running.Previous()
	from, err := watch.MeasureLiveSource(p, sourceQualification, diskOK)
	must(t, err)
	fresh := testVM(t, x.s.ledger, x.s.id, 3)
	measure := func(dst, retained VMGuard, previous LiveRunning) ([32]byte, error) {
		return dst.MeasureLiveReplica(p, targetQualification, retained, previous, diskOK)
	}
	_, err = measure(fresh, x.s, x.running)
	denied(t, err)
	must(t, x.s.ConfirmLive(x.plan.Destination, x.running))
	_, err = measure(fresh, VMGuard{}, LiveRunning{})
	denied(t, err)
	_, err = measure(x.s, x.s, x.running)
	denied(t, err)
	_, err = measure(fresh, x.d, x.running)
	denied(t, err)
	to, err := measure(fresh, x.s, x.running)
	must(t, err)
	o := LiveOrder{p, from, to}
	approved, err := o.Plan()
	must(t, err)
	offer, err := watch.OfferReviewed(o, approved, sourceQualification, diskOK)
	must(t, err)
	reserve := func(dst, retained VMGuard) error {
		_, err := dst.ReserveReviewed(approved.Source, offer, o, approved, targetQualification, retained, x.running, diskOK)
		return err
	}
	other := testVM(t, x.s.ledger, x.s.id, 4)
	denied(t, reserve(fresh, other))
	denied(t, reserve(other, x.s))
	must(t, reserve(fresh, x.s))
	refuseVMStart(t, x.s)
	refuseVMStart(t, fresh)
	refuseVMStart(t, x.d)
}
