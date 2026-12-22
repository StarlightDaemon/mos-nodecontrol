package migration

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestLiveCancellationAndStaleReceiver(t *testing.T) {
	for _, stage := range []string{"reserved", "dispatched", "receiving"} {
		t.Run(stage, func(t *testing.T) {
			x := runningPair(t)
			x.prepare(t)
			switch stage {
			case "dispatched":
				denied(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, func(s LiveStream) error { x.stream = s; return notReady() }))
			case "receiving":
				x.copy(t)
			}
			denied(t, x.s.CancelSending(x.plan.Destination, LiveCancellation{}, diskOK))
			if _, err := x.d.CancelIncoming(x.slot, notReady); err == nil {
				t.Fatal("unknown receiver")
			}
			var ack LiveCancellation
			var err error
			if stage == "receiving" {
				if _, err := x.d.CancelIncoming(x.slot, diskOK); err == nil {
					t.Fatal("missed admitted receiver")
				}
				if _, err := x.d.CancelReceiver(x.slot, sourceProcess, diskOK, diskOK); err == nil {
					t.Fatal("wrong process")
				}
				if _, err := x.d.CancelReceiver(x.slot, receiverProcess, notReady, diskOK); err == nil {
					t.Fatal("no exit evidence")
				}
				ack, err = x.d.CancelReceiver(x.slot, receiverProcess, diskOK, diskOK)
			} else {
				ack, err = x.d.CancelIncoming(x.slot, diskOK)
			}
			must(t, err)
			_, b := x.inspect(t, liveSending, liveCancelled)
			if b.Cancellation != ack {
				t.Fatal("cancellation lost")
			}
			denied(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
			if _, e := x.d.ReserveLive(x.plan.Source, x.offer, x.plan, diskOK); e == nil {
				t.Fatal("reopened cancelled session")
			}
			denied(t, x.s.CancelSending(x.plan.Source, ack, diskOK))
			denied(t, x.s.CancelSending(x.plan.Destination, ack, notReady))
			must(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
			refuseVMStart(t, x.s)
			if _, err = x.watching.OfferLive(x.plan, diskOK); err == nil {
				t.Fatal("stale watch requested a new move")
			}
			// A fresh attempt needs a new ticket even with identical plan fields.
			original, oldOffer, oldSlot, oldStream := x.watching, x.offer, x.slot, x.stream
			x.watching, err = x.s.WatchNative(sourceProcess)
			must(t, err)
			x.prepare(t)
			if x.offer == oldOffer || x.slot == oldSlot {
				t.Fatal("reused cancellation token")
			}
			denied(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
			denied(t, x.s.StartLiveCopy(x.plan.Destination, oldSlot, diskOK, func(LiveStream) error { t.Fatal("stale dispatch"); return nil }))
			denied(t, x.d.AdmitIncoming(x.plan.Source, oldStream, receiverProcess, diskOK))
			ack, err = x.d.CancelIncoming(x.slot, diskOK)
			must(t, err)
			must(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
			// The same native process and independent lifetime reference survived.
			must(t, original.RecordExit(diskOK))
			run, err := x.s.StoppedCandidate()
			must(t, err)
			must(t, x.s.FinishRun(run, func(VMRun) error { return nil }))
			startVM(t, x.s)
			refuseVMStart(t, x.d)
		})
	}
}

func TestLiveLateRecheckCannotDispatchOrResumeTwice(t *testing.T) {
	for _, edge := range []string{"dispatch", "resume"} {
		t.Run(edge, func(t *testing.T) {
			x := runningPair(t)
			x.prepare(t)
			calls, checks := 0, 0
			changed := func() error {
				checks++
				if checks == 2 {
					return notReady()
				}
				return nil
			}
			if edge == "dispatch" {
				submit := func(LiveStream) error { calls++; return nil }
				denied(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, changed, submit))
				denied(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, submit))
				ack, err := x.d.CancelIncoming(x.slot, diskOK)
				must(t, err)
				must(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
			} else {
				x.copy(t)
				x.pauseTarget(t)
				x.commit(t)
				submit := func() error { calls++; return nil }
				denied(t, x.d.ResumeLive(x.grant, receiverProcess, changed, submit))
				denied(t, x.d.ResumeLive(x.grant, receiverProcess, diskOK, submit))
				x.inspect(t, liveSent, liveResuming)
			}
			if checks != 2 || calls != 0 {
				t.Fatal("late mismatch triggered a native effect")
			}
		})
	}
}

func TestLiveCancellationDuringDispatchCannotLaunchReceiver(t *testing.T) {
	x := runningPair(t)
	x.prepare(t)
	var ack LiveCancellation
	checks := 0
	check := func() error {
		checks++
		if checks == 2 {
			var err error
			ack, err = x.d.CancelIncoming(x.slot, diskOK)
			must(t, err)
			denied(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
		}
		return nil
	}
	denied(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, check, func(s LiveStream) error {
		return x.d.AdmitIncoming(x.plan.Source, s, receiverProcess, diskOK)
	}))
	must(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
	refuseVMStart(t, x.s)
	refuseVMStart(t, x.d)
}

func TestLiveContendedResumeAndNativeStart(t *testing.T) {
	x := runningPair(t)
	x.prepare(t)
	x.copy(t)
	x.pauseTarget(t)
	x.commit(t)
	var calls atomic.Int32
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			_ = x.d.ResumeLive(x.grant, receiverProcess, diskOK, func() error { calls.Add(1); return nil })
			if x.d.PrepareNative(receiverProcess, diskOK) == nil || x.s.PrepareNative(sourceProcess, diskOK) == nil {
				t.Error("competing start")
			}
		}()
	}
	close(begin)
	wg.Wait()
	if calls.Load() > 1 {
		t.Fatal("duplicate native resume")
	}
	// Nonblocking contention can also leave the operation held.
	state, err := x.d.RecoverLive(x.plan)
	must(t, err)
	if state.Phase != liveResuming || (calls.Load() == 0 && x.d.ResumeLive(x.grant, receiverProcess, diskOK, diskOK) == nil) {
		t.Fatal("lost hold")
	}
	refuseVMStart(t, x.s)
	refuseVMStart(t, x.d)
}
