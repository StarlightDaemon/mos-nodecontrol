package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type livePair struct {
	s, d     VMGuard
	plan     LivePlan
	watching VMWatch
	offer    LiveOffer
	slot     LiveSlot
	stream   LiveStream
	pause    LivePause
	grant    LiveGrant
	running  LiveRunning
}

func TestLiveRecordDoesNotChangeLegacyEncodingOrAllowDowngrades(t *testing.T) {
	x := runningPair(t)
	saved, err := x.s.ledger.readRecord(x.s.id)
	must(t, err)
	raw, err := json.Marshal(saved)
	must(t, err)
	if strings.Contains(string(raw), "vm_live") || strings.Contains(string(raw), "vm_origin") || strings.Contains(string(raw), "vm_imported") || saved.Version != vmVersion {
		t.Fatal("pre-live encoding changed")
	}
	x.prepare(t)
	x.copy(t)
	x.pauseTarget(t)
	for _, v := range []VMGuard{x.s, x.d} {
		a, err := v.ledger.readRecord(v.id)
		must(t, err)
		if a.Version != vmLiveVersion {
			t.Fatal("live record version")
		}
		for index, alter := range []func(*authority){
			func(b *authority) { b.Version = vmVersion }, func(b *authority) { b.VMImported = true },
			func(b *authority) { b.Live.Receipt.Plan.Bytes = 0 }, func(b *authority) { b.Live.Receipt.Plan.Layout = [32]byte{} },
			func(b *authority) { b.Live.Receipt.Plan.Review = [32]byte{} }, func(b *authority) { b.Live.Receipt.Slot = "" }, func(b *authority) { b.Phase = "owner" },
			func(b *authority) { b.Live.Confirmed = true }, func(b *authority) { b.Live.Receipt.Decision = uuid.NewString() },
		} {
			b := a
			alter(&b)
			if b.validFor(b.Node, b.Workload) {
				t.Fatal("mismatched handover state", a.Phase, index)
			}
		}
	}
	for _, value := range []any{x.offer, x.slot, x.stream, x.pause, x.plan} {
		if text := fmt.Sprintf("%v %#v", value, value); strings.Contains(text, x.plan.Workload) || strings.Contains(text, x.plan.Source) {
			t.Fatal("handshake metadata in diagnostics")
		}
	}
	writeAuthority(t, x.s.ledger, x.s.id, saved)
	refuseVMStart(t, x.s)
	if _, err = x.s.WatchNative(sourceProcess); err == nil {
		t.Fatal("rolled back the running reservation")
	}
	if _, err = x.s.RecoverLive(x.plan); err == nil {
		t.Fatal("recovered through a torn authority record")
	}
}

var sourceProcess = [32]byte{11}
var receiverProcess = [32]byte{22}
var checkpoint = [32]byte{33}

func notReady() error { return errors.New("unverified") }
func denied(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("unexpected permission")
	}
}

func runningPair(t *testing.T) *livePair {
	t.Helper()
	s, d, g := vmMove(t)
	must(t, s.Adopt())
	must(t, s.PrepareNative(sourceProcess, diskOK))
	must(t, s.AdmitNative(sourceProcess, diskOK))
	p := LivePlan{Transaction: g.Transaction, Workload: g.Workload, Source: g.Source, Destination: g.Destination, Epoch: 2, Layout: [32]byte{9}, Bytes: 4096, Review: [32]byte{57}}
	watch, err := s.WatchNative(sourceProcess)
	must(t, err)
	return &livePair{s: s, d: d, plan: p, watching: watch}
}
func (x *livePair) prepare(t *testing.T) {
	t.Helper()
	var err error
	x.offer, err = x.watching.OfferLive(x.plan, diskOK)
	must(t, err)
	x.slot, err = x.d.ReserveLive(x.plan.Source, x.offer, x.plan, diskOK)
	must(t, err)
}
func (x *livePair) copy(t *testing.T) {
	t.Helper()
	must(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, func(msg LiveStream) error { x.stream = msg; return nil }))
	must(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
}
func (x *livePair) pauseTarget(t *testing.T) {
	t.Helper()
	var err error
	x.pause, err = x.d.CommitPause(x.slot, receiverProcess, checkpoint, diskOK)
	must(t, err)
}
func (x *livePair) commit(t *testing.T) {
	t.Helper()
	must(t, x.watching.RecordExit(diskOK))
	var err error
	x.grant, err = x.s.RelinquishLive(x.plan.Destination, x.pause, checkpoint, diskOK)
	must(t, err)
	must(t, x.d.AcceptLive(x.plan.Source, x.grant, receiverProcess, diskOK))
}
func (x *livePair) inspect(t *testing.T, s, d string) (LiveRecovery, LiveRecovery) {
	t.Helper()
	// Every transition must remain safe through a fresh open of each ledger.
	x.s = testVM(t, x.s.ledger, x.plan.Workload, 1)
	x.d = testVM(t, x.d.ledger, x.plan.Workload, 2)
	a, err := x.s.RecoverLive(x.plan)
	must(t, err)
	b, err := x.d.RecoverLive(x.plan)
	must(t, err)
	if a.Phase != s || b.Phase != d {
		t.Fatalf("unexpected phases %s %s", a.Phase, b.Phase)
	}
	for _, v := range []VMGuard{x.s, x.d} {
		refuseVMStart(t, v)
		denied(t, v.PrepareNative(sourceProcess, diskOK))
		denied(t, v.Adopt())
		denied(t, v.ledger.Adopt(x.plan.Workload))
		if _, err := v.StoppedCandidate(); err == nil {
			t.Fatal("released a live handover")
		}
	}
	return a, b
}

func TestLiveCopyPausedCommitResumedAfterLostReplies(t *testing.T) {
	x := runningPair(t)
	x.prepare(t)
	a, b := x.inspect(t, liveSending, liveIncoming)
	if a.Offer != x.offer || b.Slot != x.slot || a.DispatchRecorded || a.SourceExited {
		t.Fatal("reservation reply")
	}
	again, err := x.d.ReserveLive(x.plan.Source, a.Offer, x.plan, diskOK)
	must(t, err)
	if again != b.Slot {
		t.Fatal("duplicate slot")
	}
	x.copy(t)
	a, b = x.inspect(t, liveSending, liveReceiving)
	if !a.DispatchRecorded || b.Slot != x.slot {
		t.Fatal("receiver not pinned")
	}
	denied(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
	denied(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, func(LiveStream) error { t.Fatal("repeated copy"); return nil }))
	x.pauseTarget(t)
	_, b = x.inspect(t, liveSending, livePaused)
	if b.Pause != x.pause {
		t.Fatal("pause reply")
	}
	if _, err = x.s.RelinquishLive(x.plan.Destination, x.pause, checkpoint, diskOK); err == nil {
		t.Fatal("source still running")
	}
	if _, err = x.d.CancelIncoming(x.slot, diskOK); err == nil {
		t.Fatal("cancelled a promised pause")
	}
	if _, err = x.d.CancelReceiver(x.slot, receiverProcess, diskOK, diskOK); err == nil {
		t.Fatal("withdrew a promised pause")
	}
	must(t, x.watching.RecordExit(diskOK))
	a, b = x.inspect(t, liveSending, livePaused)
	if !a.SourceExited || a.Grant != (LiveGrant{}) {
		t.Fatal("exit granted authority")
	}
	g, err := x.s.RelinquishLive(x.plan.Destination, b.Pause, checkpoint, diskOK)
	must(t, err)
	a, _ = x.inspect(t, liveSent, livePaused)
	if a.Grant != g || a.Confirmed {
		t.Fatal("lost source decision")
	}
	againGrant, err := x.s.RelinquishLive(x.plan.Destination, b.Pause, checkpoint, notReady)
	must(t, err)
	if g != againGrant {
		t.Fatal("second source decision")
	}
	denied(t, x.d.ResumeLive(g, receiverProcess, diskOK, diskOK))
	must(t, x.d.AcceptLive(x.plan.Source, a.Grant, receiverProcess, diskOK))
	must(t, x.d.AcceptLive(x.plan.Source, a.Grant, receiverProcess, diskOK))
	_, b = x.inspect(t, liveSent, liveAccepted)
	if b.Grant != g {
		t.Fatal("acceptance lost")
	}
	count := 0
	resume := func() error { count++; return notReady() }
	denied(t, x.d.ResumeLive(g, receiverProcess, diskOK, resume))
	_, b = x.inspect(t, liveSent, liveResuming)
	denied(t, x.d.ResumeLive(b.Grant, receiverProcess, diskOK, resume))
	denied(t, x.d.AcceptLive(x.plan.Source, g, receiverProcess, diskOK))
	if count != 1 {
		t.Fatal("uncertain resume repeated")
	}
	if _, err = x.d.VerifyLiveRunning(g, receiverProcess, notReady); err == nil {
		t.Fatal("unverified activation")
	}
	running, err := x.d.VerifyLiveRunning(b.Grant, receiverProcess, diskOK)
	must(t, err)
	a, b = x.inspect(t, liveSent, "owner")
	if b.Running != running || a.Confirmed {
		t.Fatal("lost activation")
	}
	must(t, x.s.ConfirmLive(x.plan.Destination, b.Running))
	a, b = x.inspect(t, liveSent, "owner")
	if !a.Confirmed {
		t.Fatal("source did not retain acknowledgement")
	}
	if _, err = x.d.WatchNative(sourceProcess); err == nil {
		t.Fatal("source runtime accepted on destination")
	}
	watcher, err := x.d.WatchNative(receiverProcess)
	must(t, err)
	if watcher.run.Attempt == x.slot.r.Slot || watcher.run.Epoch != x.plan.Epoch {
		t.Fatal("local run identity")
	}
	must(t, watcher.RecordExit(diskOK))
	stop, err := x.d.StoppedCandidate()
	must(t, err)
	must(t, x.d.FinishRun(stop, func(VMRun) error { return nil }))
	if _, err = x.d.VerifyLiveRunning(g, receiverProcess, diskOK); err == nil {
		t.Fatal("resurrected activation")
	}
	startVM(t, x.d)
	refuseVMStart(t, x.s)
}

func TestLiveOnlyReviewedOfferAndExactPause(t *testing.T) {
	x := runningPair(t)
	for _, edit := range []func(*LivePlan){
		func(p *LivePlan) { p.Source = p.Destination }, func(p *LivePlan) { p.Destination = "" }, func(p *LivePlan) { p.Transaction = "invalid" },
		func(p *LivePlan) { p.Epoch++ }, func(p *LivePlan) { p.Workload = uuid.NewString() }, func(p *LivePlan) { p.Review = [32]byte{} },
	} {
		bad := x.plan
		edit(&bad)
		if _, err := x.watching.OfferLive(bad, diskOK); err == nil {
			t.Fatal("bad offer")
		}
	}
	if _, err := x.watching.OfferLive(x.plan, notReady); err == nil {
		t.Fatal("unverified copy")
	}
	x.prepare(t)
	other := x.plan
	other.Review[4]++
	if _, err := x.d.ReserveLive(x.plan.Source, x.offer, other, diskOK); err == nil {
		t.Fatal("wrong approval")
	}
	if _, err := x.d.ReserveLive(x.plan.Destination, x.offer, x.plan, diskOK); err == nil {
		t.Fatal("wrong sender")
	}
	denied(t, x.s.StartLiveCopy(x.plan.Source, x.slot, diskOK, func(LiveStream) error { t.Fatal("foreign start"); return nil }))
	x.copy(t)
	if _, err := x.d.CommitPause(x.slot, sourceProcess, checkpoint, diskOK); err == nil {
		t.Fatal("wrong instance")
	}
	if _, err := x.d.CommitPause(x.slot, receiverProcess, checkpoint, notReady); err == nil {
		t.Fatal("unverified pause")
	}
	x.pauseTarget(t)
	must(t, x.watching.RecordExit(diskOK))
	if _, err := x.s.RelinquishLive(x.plan.Destination, x.pause, sourceProcess, diskOK); err == nil {
		t.Fatal("wrong disk generation")
	}
	if _, err := x.s.RelinquishLive(x.plan.Destination, x.pause, checkpoint, notReady); err == nil {
		t.Fatal("unverified writer")
	}
	g, err := x.s.RelinquishLive(x.plan.Destination, x.pause, checkpoint, diskOK)
	must(t, err)
	for _, edit := range []func(*liveReceipt){
		func(r *liveReceipt) { r.Plan.Review[4]++ }, func(r *liveReceipt) { r.Plan.Epoch++ }, func(r *liveReceipt) { r.Session = uuid.NewString() },
		func(r *liveReceipt) { r.Image = liveDigest(sourceProcess) }, func(r *liveReceipt) { r.Slot = uuid.NewString() }, func(r *liveReceipt) { r.Decision = "" },
	} {
		bad := g
		edit(&bad.granted)
		denied(t, x.d.AcceptLive(x.plan.Source, bad, receiverProcess, diskOK))
	}
	denied(t, x.d.AcceptLive(x.plan.Destination, g, receiverProcess, diskOK))
	denied(t, x.d.AcceptLive(x.plan.Source, g, sourceProcess, diskOK))
	denied(t, x.d.AcceptLive(x.plan.Source, g, receiverProcess, notReady))
	a, _ := x.inspect(t, liveSent, livePaused)
	b, err := json.Marshal(a)
	must(t, err)
	out := fmt.Sprintf("%s %v %#v", b, a, a)
	if strings.Contains(out, x.plan.Source) || strings.Contains(out, x.plan.Workload) || strings.Contains(out, g.granted.Decision) {
		t.Fatal("private receipt exposed")
	}
}
