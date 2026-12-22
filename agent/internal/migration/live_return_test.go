package migration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func activatedLive(t *testing.T) *livePair {
	t.Helper()
	x := runningPair(t)
	x.prepare(t)
	x.copy(t)
	x.pauseTarget(t)
	x.commit(t)
	must(t, x.d.ResumeLive(x.grant, receiverProcess, diskOK, diskOK))
	var err error
	x.running, err = x.d.VerifyLiveRunning(x.grant, receiverProcess, diskOK)
	must(t, err)
	return x
}

func returnOffer(t *testing.T, x *livePair) (LivePlan, LiveOffer, VMWatch) {
	t.Helper()
	p := LivePlan{Transaction: uuid.NewString(), Workload: x.plan.Workload, Source: x.plan.Destination, Destination: x.plan.Source, Epoch: 3, Layout: x.plan.Layout, Bytes: x.plan.Bytes, Review: [32]byte{12}}
	watch, err := x.d.WatchNative(receiverProcess)
	must(t, err)
	if _, err = watch.OfferLive(p, diskOK); err == nil {
		t.Fatal("direct return omitted the last decision")
	}
	p.Previous = x.running.Previous()
	bad := p
	bad.Transaction = x.plan.Transaction
	if _, err = watch.OfferLive(bad, diskOK); err == nil {
		t.Fatal("previous transaction reused")
	}
	offer, err := watch.OfferLive(p, diskOK)
	must(t, err)
	return p, offer, watch
}

func TestLiveDirectReturnRequiresConfirmedDecisionAndDifferentDisk(t *testing.T) {
	x := activatedLive(t)
	p, o, watch := returnOffer(t, x)
	fresh := testVM(t, x.s.ledger, x.plan.Workload, 3)
	if _, err := fresh.ReserveLiveReturn(x.s, x.running, p.Source, o, p, diskOK); err == nil {
		t.Fatal("unconfirmed arrival")
	}
	must(t, x.s.ConfirmLive(x.plan.Destination, x.running))
	if _, err := x.s.ReserveLiveReturn(x.s, x.running, p.Source, o, p, diskOK); err == nil {
		t.Fatal("would overwrite the retained source")
	}
	if _, err := fresh.ReserveLive(p.Source, o, p, diskOK); err == nil {
		t.Fatal("bypassed retained owner")
	}
	wrong := testVM(t, x.s.ledger, x.plan.Workload, 9)
	if _, err := fresh.ReserveLiveReturn(wrong, x.running, p.Source, o, p, diskOK); err == nil {
		t.Fatal("wrong retained registration")
	}
	if _, err := fresh.ReserveLiveReturn(x.s, x.running, p.Source, o, p, notReady); err == nil {
		t.Fatal("disk recheck failed")
	}
	slot, err := fresh.ReserveLiveReturn(x.s, x.running, p.Source, o, p, diskOK)
	must(t, err)
	again, err := fresh.ReserveLiveReturn(x.s, x.running, p.Source, o, p, diskOK)
	must(t, err)
	if slot != again {
		t.Fatal("retry changed slot")
	}
	if _, err := fresh.ReserveLiveReturn(wrong, x.running, p.Source, o, p, diskOK); err == nil {
		t.Fatal("retry lost previous binding")
	}
	if _, err := x.s.RecoverLive(x.plan); err == nil {
		t.Fatal("old registration survived")
	}
	var stream LiveStream
	must(t, x.d.StartLiveCopy(p.Destination, slot, diskOK, func(m LiveStream) error { stream = m; return nil }))
	native := [32]byte{41}
	image := [32]byte{42}
	must(t, fresh.AdmitIncoming(p.Source, stream, native, diskOK))
	paused, err := fresh.CommitPause(slot, native, image, diskOK)
	must(t, err)
	must(t, watch.RecordExit(diskOK))
	grant, err := x.d.RelinquishLive(p.Destination, paused, image, diskOK)
	must(t, err)
	denied(t, fresh.AcceptLive(p.Source, x.grant, native, diskOK))
	must(t, fresh.AcceptLive(p.Source, grant, native, diskOK))
	must(t, fresh.ResumeLive(grant, native, diskOK, diskOK))
	arrival, err := fresh.VerifyLiveRunning(grant, native, diskOK)
	must(t, err)
	must(t, x.d.ConfirmLive(p.Destination, arrival))
	refuseVMStart(t, x.s)
	refuseVMStart(t, x.d)
	refuseVMStart(t, fresh)
	w, err := fresh.WatchNative(native)
	must(t, err)
	if w.run.Epoch != 3 {
		t.Fatal("return epoch")
	}
	must(t, w.RecordExit(diskOK))
	stop, err := fresh.StoppedCandidate()
	must(t, err)
	must(t, fresh.FinishRun(stop, func(VMRun) error { return nil }))
	// A future independently stopped transfer may now fence the real owner.
	g := Grant{Transaction: uuid.NewString(), Workload: p.Workload, Source: p.Destination, Destination: p.Source, Epoch: 4, VM: true, KeepStopped: true}
	must(t, fresh.Fence(g, &fakeRuntime{}))
	refuseVMStart(t, fresh)
}

func TestLiveNoRecreationAfterMissingOrReplacedRecord(t *testing.T) {
	for _, item := range []string{"record", "floor", "both", "other", "restored"} {
		t.Run(item, func(t *testing.T) {
			x := activatedLive(t)
			must(t, x.s.ConfirmLive(x.plan.Destination, x.running))
			p, o, _ := returnOffer(t, x)
			base := filepath.Join(x.s.ledger.Dir, x.plan.Workload)
			switch item {
			case "record", "both":
				must(t, os.Remove(base+".json"))
			case "floor":
				must(t, os.Remove(base+".lock"))
			case "other", "restored":
				data, err := x.s.ledger.readRecord(x.plan.Workload)
				must(t, err)
				if item == "other" {
					data.Live.Receipt.Decision = uuid.NewString()
				} else {
					data.Live.Confirmed = false
					data.VMRevision--
				}
				writeAuthority(t, x.s.ledger, x.plan.Workload, data)
			}
			if item == "both" {
				must(t, os.Remove(base+".lock"))
			}
			fresh := testVM(t, x.s.ledger, x.plan.Workload, 3)
			if _, err := fresh.ReserveLiveReturn(x.s, x.running, p.Source, o, p, diskOK); err == nil {
				t.Fatal("replaced local state accepted")
			}
			if _, err := fresh.ReserveLive(p.Source, o, p, diskOK); err == nil {
				t.Fatal("converted to new reservation")
			}
			refuseVMStart(t, x.s)
			refuseVMStart(t, fresh)
			if item == "both" {
				if _, e := os.Lstat(base + ".lock"); !os.IsNotExist(e) {
					t.Fatal("unexpected new lock")
				}
			}
		})
	}
}
