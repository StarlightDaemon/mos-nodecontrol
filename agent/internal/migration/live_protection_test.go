package migration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestProtectedLiveDecisions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to bool
		version  int
	}{
		{"direct", false, false, 4}, {"upgrade", false, true, 9}, {"protected", true, true, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := runningPair(t)
			x.plan.SourceEncrypted, x.plan.DestinationEncrypted = tc.from, tc.to
			if !x.plan.valid() || x.plan.MatchesStorage(true, !tc.from) || x.plan.MatchesStorage(false, !tc.to) {
				t.Fatal("role mismatch")
			}
			if !tc.to {
				raw, err := json.Marshal(x.plan)
				must(t, err)
				if strings.Contains(string(raw), "Encrypted") {
					t.Fatal("changed legacy approval")
				}
			}
			check := func(v VMGuard) {
				t.Helper()
				a, err := v.ledger.readRecord(v.id)
				must(t, err)
				if a.Version != tc.version {
					t.Fatalf("wrong version %d", a.Version)
				}
				bad := a
				if bad.Live != (liveRecord{}) {
					bad.Live.Receipt.Plan.DestinationEncrypted = !tc.to
				} else {
					bad.Origin.Plan.DestinationEncrypted = !tc.to
				}
				if bad.validFor(v.ledger.Node, v.id) {
					t.Fatal("changed destination storage")
				}
				bad = a
				if bad.Live != (liveRecord{}) {
					bad.Live.Receipt.Plan.SourceEncrypted = !tc.from
				} else {
					bad.Origin.Plan.SourceEncrypted = !tc.from
				}
				if bad.validFor(v.ledger.Node, v.id) {
					t.Fatal("changed source storage")
				}
			}
			x.prepare(t)
			check(x.s)
			check(x.d)
			x.copy(t)
			x.pauseTarget(t)
			x.inspect(t, liveSending, livePaused)
			check(x.s)
			check(x.d)
			x.commit(t)
			must(t, x.d.ResumeLive(x.grant, receiverProcess, diskOK, diskOK))
			active, err := x.d.VerifyLiveRunning(x.grant, receiverProcess, diskOK)
			must(t, err)
			must(t, x.s.ConfirmLive(x.plan.Destination, active))
			x.inspect(t, liveSent, "owner")
			check(x.s)
			check(x.d)
			w, err := x.d.WatchNative(receiverProcess)
			must(t, err)
			if tc.to {
				p := x.plan
				p.Epoch++
				p.Source, p.Destination = x.plan.Destination, uuid.NewString()
				p.Transaction = uuid.NewString()
				p.SourceEncrypted = false
				if _, err := w.OfferLive(p, diskOK); err == nil {
					t.Fatal("claimed direct source after encrypted arrival")
				}
				p.SourceEncrypted = true
				p.DestinationEncrypted = false
				if _, err := w.OfferLive(p, diskOK); err == nil {
					t.Fatal("weaker destination")
				}
				p.Destination, p.DestinationEncrypted, p.Previous = x.plan.Source, tc.from, active.Previous()
				if !tc.from {
					if _, err := w.OfferLive(p, diskOK); err == nil {
						t.Fatal("downgraded direct return")
					}
					p.DestinationEncrypted = true
					if _, err := w.OfferLive(p, diskOK); err == nil {
						t.Fatal("substituted encrypted retained storage")
					}
				}
			}
			must(t, w.RecordExit(diskOK))
			stop, err := x.d.StoppedCandidate()
			must(t, err)
			must(t, x.d.FinishRun(stop, func(VMRun) error { return nil }))
			g := Grant{Workload: x.plan.Workload, Transaction: uuid.NewString(), Source: x.plan.Destination, Destination: uuid.NewString(), Epoch: 3, VM: true, KeepStopped: true}
			if tc.to {
				rt := &fakeRuntime{}
				if x.d.CheckStoppedIntent(g) == nil || x.d.FenceInactive(g, diskOK) == nil || x.d.Fence(g, rt) == nil || rt.quarantined {
					t.Fatal("stopped downgrade after live arrival")
				}
				g.ProtectedVM = true
			}
			must(t, x.d.FenceInactive(g, diskOK))
			if phase, _, got, err := x.d.ledger.Inspect(x.d.id); err != nil || phase != "fenced" || got != g {
				t.Fatal("failed transition to stopped")
			}
		})
	}
}

func TestProtectedLiveMismatchAndRecovery(t *testing.T) {
	p := liveParticipants(t, "third")
	p.plan.SourceEncrypted = true
	if p.plan.valid() || p.plan.MatchesStorage(false, false) || p.plan.MatchesStorage(true, true) {
		t.Fatal("accepted downgrade")
	}
	if _, err := p.watching.OfferLive(p.plan, diskOK); err == nil {
		t.Fatal("offered downgrade")
	}
	p.plan.DestinationEncrypted = true
	p.left.Plan = p.plan
	p.left.Current = acceptLive(p.left)
	var err error
	p.offer, err = p.watching.OfferLive(p.plan, diskOK)
	must(t, err)
	deliver[LiveOffer](t, p, false)
	p.right.Plan = p.plan
	p.right.Current = acceptLive(p.right)
	offer := deliver[LiveOffer](t, p, true)
	p.slot, err = p.d.ReserveLive(p.plan.Source, offer, p.plan, diskOK)
	must(t, err)
	if deliver[LiveSlot](t, p, true) != p.slot {
		t.Fatal("lost reservation")
	}
	cancelled, err := p.d.CancelIncoming(p.slot, diskOK)
	must(t, err)
	must(t, p.s.CancelSending(p.plan.Destination, cancelled, diskOK))
	wrong := p.plan
	wrong.SourceEncrypted = false
	wrong.Transaction = uuid.NewString()
	if _, err := p.watching.OfferLive(wrong, diskOK); err == nil {
		t.Fatal("reused cancelled watch")
	}
	p.watching, err = p.s.WatchNative(sourceProcess)
	must(t, err)
	changed, err := p.watching.OfferLive(wrong, diskOK)
	must(t, err)
	if _, err := p.d.ReserveLive(wrong.Source, changed, wrong, diskOK); err == nil {
		t.Fatal("changed storage on cancelled reservation")
	}
	if _, err := p.d.RecoverLive(wrong); err == nil {
		t.Fatal("recovered different attempt")
	}
}

func TestProtectedLiveAfterStoppedArrival(t *testing.T) {
	first, src, g := vmMove(t)
	g.ProtectedVM = true
	must(t, first.Adopt())
	must(t, first.FenceInactive(g.intent(), diskOK))
	must(t, src.Prepare(g, &fakeRuntime{}))
	_, err := first.Relinquish(g.Destination, g, diskOK)
	must(t, err)
	must(t, src.Accept(g.Source, g, diskOK))
	must(t, first.ConfirmActivation(g))
	must(t, src.PrepareNative(sourceProcess, diskOK))
	must(t, src.AdmitNative(sourceProcess, diskOK))
	w, err := src.WatchNative(sourceProcess)
	must(t, err)
	dst := testVM(t, newLedger(t), src.id, 3)
	p := LivePlan{Transaction: uuid.NewString(), Workload: src.id, Source: src.ledger.Node, Destination: dst.ledger.Node, Epoch: 3, Review: [32]byte{1}, Layout: [32]byte{2}, Bytes: 4096}
	if _, err := w.OfferLive(p, diskOK); err == nil {
		t.Fatal("lost stopped receipt")
	}
	p.DestinationEncrypted = true
	if _, err := w.OfferLive(p, diskOK); err == nil {
		t.Fatal("misidentified source")
	}
	p.SourceEncrypted = true
	o, err := w.OfferLive(p, diskOK)
	must(t, err)
	slot, err := dst.ReserveLive(p.Source, o, p, diskOK)
	must(t, err)
	saved, err := src.ledger.readRecord(src.id)
	must(t, err)
	if saved.Version != vmLiveProtectedVersion || saved.Transfer != g {
		t.Fatal("missing previous decision")
	}
	ack, err := dst.CancelIncoming(slot, diskOK)
	must(t, err)
	must(t, src.CancelSending(p.Destination, ack, diskOK))
	saved, err = src.ledger.readRecord(src.id)
	must(t, err)
	if saved.Version != vmProtectedVersion || saved.Transfer != g || saved.Phase != "owner" {
		t.Fatal("lost stopped grant after cancellation")
	}
	refuseVMStart(t, first)
	refuseVMStart(t, dst)
}
