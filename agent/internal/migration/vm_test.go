package migration

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testVM(t *testing.T, l Ledger, id string, pin byte) VMGuard {
	t.Helper()
	v, err := l.BindVM(id, [32]byte{pin})
	must(t, err)
	return v
}

func vmMove(t *testing.T) (VMGuard, VMGuard, Grant) {
	t.Helper()
	a, b := newLedger(t), newLedger(t)
	id := uuid.NewString()
	src, dst := testVM(t, a, id, 1), testVM(t, b, id, 2)
	g := Grant{Transaction: uuid.NewString(), Workload: id, Source: a.Node, Destination: b.Node, Epoch: 2, Digest: strings.Repeat("ab", 32), KeepStopped: true, VM: true}
	return src, dst, g
}

func refuseVMStart(t *testing.T, v VMGuard) {
	t.Helper()
	if run, e := v.ReserveStart(); e == nil || run != (VMRun{}) {
		t.Fatal("unexpected VM start permission")
	}
	if v.ledger.MayStart(v.id) {
		t.Fatal("container guard authorized a VM")
	}
}

func startVM(t *testing.T, v VMGuard) VMRun {
	t.Helper()
	run, err := v.ReserveStart()
	must(t, err)
	if !validID(run.Attempt) || run.Workload != v.id || run.Node != v.ledger.Node || run.Epoch == 0 || run.Revision == 0 {
		t.Fatal("incomplete reservation")
	}
	must(t, v.Recheck(run))
	refuseVMStart(t, v)
	return run
}

func diskOK() error { return nil }

func TestVMGuardRoundTrip(t *testing.T) {
	src, dst, g := vmMove(t)
	refuseVMStart(t, src)
	if _, err := src.Outstanding(); err == nil {
		t.Fatal("absent record read as idle")
	}
	files, err := os.ReadDir(src.ledger.Dir)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("a start check initialized VM state")
	}
	must(t, src.Adopt())
	if src.Adopt() == nil || src.ledger.MayStart(src.id) {
		t.Fatal("duplicate adoption or untyped start")
	}
	var retained VMGuard
	var previous Grant
	for leg := 0; leg < 2; leg++ {
		run := startVM(t, src)
		rt := &fakeRuntime{}
		if src.Fence(g, rt) == nil || rt.quarantined {
			t.Fatal("fenced across a launch")
		}
		must(t, src.FinishRun(run, func(got VMRun) error {
			if got != run {
				t.Fatal("wrong stop identity")
			}
			return nil
		}))
		rt.fail = true
		if src.Fence(g, rt) == nil {
			t.Fatal("accepted a failed quarantine")
		}
		refuseVMStart(t, src)
		refuseVMStart(t, dst)
		rt.fail = false
		must(t, src.Fence(g, rt))
		refuseVMStart(t, src)
		if !rt.quarantined {
			t.Fatal("no quarantine")
		}
		prepare := func() error {
			if leg == 0 {
				return dst.Prepare(g, rt)
			}
			return dst.PrepareReturn(retained, previous, g, rt)
		}
		rt.fail = true
		if prepare() == nil {
			t.Fatal("accepted failed preparation")
		}
		refuseVMStart(t, dst)
		rt.fail = false
		must(t, prepare())
		must(t, prepare())
		refuseVMStart(t, dst)
		if !rt.prepared {
			t.Fatal("no preparation")
		}
		if _, e := src.Relinquish(g.Source, g, diskOK); e == nil {
			t.Fatal("wrong recipient")
		}
		granted, e := src.Relinquish(g.Destination, g, diskOK)
		must(t, e)
		retry, e := src.Relinquish(g.Destination, g, diskOK)
		must(t, e)
		if granted != g || retry != g {
			t.Fatal("grant changed")
		}
		refuseVMStart(t, src)
		refuseVMStart(t, dst)
		if dst.Accept(g.Destination, g, diskOK) == nil {
			t.Fatal("wrong source")
		}
		changed := g
		changed.Digest = strings.Repeat("42", 32)
		if dst.Accept(g.Source, changed, diskOK) == nil {
			t.Fatal("accepted the wrong disk digest")
		}
		must(t, dst.Accept(g.Source, g, diskOK))
		must(t, dst.Accept(g.Source, g, diskOK))
		must(t, src.ConfirmActivation(g))
		refuseVMStart(t, src)
		if dst.ledger.MayStart(dst.id) || dst.Recheck(run) == nil {
			t.Fatal("wrong guard authorized the new owner")
		}
		if active, e := dst.Outstanding(); e != nil || active != (VMRun{}) {
			t.Fatal("handover must leave the VM off")
		}
		retained, previous = src, g
		src, dst = dst, testVM(t, retained.ledger, retained.id, byte(3+leg))
		g.Source, g.Destination = g.Destination, g.Source
		g.Transaction = uuid.NewString()
		g.Epoch++
	}
	if run := startVM(t, src); run.Epoch != 3 {
		t.Fatal("stale epoch after return")
	}
	refuseVMStart(t, dst)
	refuseVMStart(t, retained)
}

func TestVMGuardRestartAndDelayedRelease(t *testing.T) {
	src, dst, g := vmMove(t)
	must(t, src.Adopt())
	run := startVM(t, src)
	restored := testVM(t, Ledger{Dir: src.ledger.Dir, Node: src.ledger.Node}, src.id, 1)
	outstanding, err := restored.Outstanding()
	must(t, err)
	if outstanding != run {
		t.Fatal("lost launch reservation")
	}
	refuseVMStart(t, restored)
	changed := testVM(t, src.ledger, src.id, 7)
	refuseVMStart(t, changed)
	if changed.Recheck(run) == nil || dst.Recheck(run) == nil || changed.Fence(g, &fakeRuntime{}) == nil {
		t.Fatal("changed local identity")
	}
	if restored.FinishRun(run, nil) == nil || restored.FinishRun(run, func(VMRun) error { return errors.New("unknown") }) == nil {
		t.Fatal("missing positive stop evidence")
	}
	refuseVMStart(t, restored)
	stopped := func(VMRun) error { return nil }
	must(t, restored.FinishRun(run, stopped))
	next := startVM(t, restored)
	if next.Attempt == run.Attempt || next.Revision <= run.Revision {
		t.Fatal("reused reservation")
	}
	for _, mutate := range []func(*VMRun){
		func(r *VMRun) { r.Attempt = run.Attempt }, func(r *VMRun) { r.Epoch++ }, func(r *VMRun) { r.Revision-- },
		func(r *VMRun) { r.Workload = uuid.NewString() }, func(r *VMRun) { r.Node = dst.ledger.Node },
	} {
		stale := next
		mutate(&stale)
		if restored.Recheck(stale) == nil || restored.FinishRun(stale, func(VMRun) error { t.Fatal("checked stale release"); return nil }) == nil {
			t.Fatal("accepted a different launch")
		}
	}
	if restored.FinishRun(run, stopped) == nil || restored.Recheck(run) == nil {
		t.Fatal("delayed release cleared a new launch")
	}
	must(t, restored.Recheck(next))
}

func TestVMGuardIsolation(t *testing.T) {
	src, dst, g := vmMove(t)
	if _, err := src.ledger.BindVM(src.id, [32]byte{}); err == nil {
		t.Fatal("empty binding")
	}
	if _, err := src.ledger.BindVM("../other", [32]byte{1}); err == nil {
		t.Fatal("bad workload")
	}
	if (VMGuard{}).Adopt() == nil {
		t.Fatal("zero guard")
	}
	must(t, src.Adopt())
	plain, live, other := g, g, g
	plain.VM = false
	live.KeepStopped = false
	other.Workload = uuid.NewString()
	rt := &fakeRuntime{}
	for _, bad := range []Grant{plain, live, other} {
		if src.Fence(bad, rt) == nil || dst.Prepare(bad, rt) == nil || dst.Accept(bad.Source, bad, diskOK) == nil || src.ConfirmActivation(bad) == nil {
			t.Fatal("wrong protocol")
		}
		if _, err := src.Relinquish(bad.Destination, bad, diskOK); err == nil {
			t.Fatal("issued invalid grant")
		}
	}
	if src.ledger.Fence(g, rt) == nil || src.ledger.Fence(plain, rt) == nil || dst.ledger.Prepare(g, rt) == nil || rt.quarantined || rt.prepared {
		t.Fatal("crossed container boundary")
	}
	must(t, dst.ledger.Adopt(g.Workload))
	refuse := dst.Prepare(g, rt)
	if refuse == nil || rt.prepared || !dst.ledger.MayStart(g.Workload) {
		t.Fatal("rebound an existing container")
	}
	if _, err := dst.ReserveStart(); err == nil {
		t.Fatal("unbound record granted a launch")
	}
}

func TestVMGuardPosition(t *testing.T) {
	for _, damage := range []string{"idle replay", "lost run", "interrupted sync", "future record", "legacy record", "empty floor", "legacy floor", "misplaced floor", "damaged floor", "absent lock", "redirected lock", "redirected record", "extra link", "public record", "public lock", "wrong owner"} {
		t.Run(damage, func(t *testing.T) {
			src, _, g := vmMove(t)
			must(t, src.Adopt())
			base := filepath.Join(src.ledger.Dir, src.id)
			jsonFile, lockFile := base+".json", base+".lock"
			old, e := os.ReadFile(jsonFile)
			must(t, e)
			run := startVM(t, src)
			floor, e := os.ReadFile(lockFile)
			must(t, e)
			if !bytes.HasPrefix(floor, []byte("NC2 ")) {
				t.Fatal("VM lock format missing")
			}
			switch damage {
			case "idle replay":
				must(t, os.WriteFile(jsonFile, old, 0600))
			case "lost run", "future record":
				a, err := src.ledger.readRecord(src.id)
				must(t, err)
				a.VMRun = ""
				if damage == "future record" {
					a.VMRevision++
				}
				writeAuthority(t, src.ledger, src.id, a)
			case "interrupted sync":
				must(t, src.FinishRun(run, func(VMRun) error { return nil }))
				must(t, os.WriteFile(lockFile, floor, 0600))
			case "legacy record":
				writeAuthority(t, src.ledger, src.id, authority{Version: 1, Node: src.ledger.Node, Workload: src.id, Epoch: 1, Phase: "owner"})
			case "empty floor":
				must(t, os.Truncate(lockFile, 0))
			case "legacy floor":
				must(t, os.WriteFile(lockFile, []byte((position{epoch: 1, step: 2}).text()), 0600))
			case "misplaced floor":
				must(t, os.WriteFile(lockFile, []byte((position{epoch: 1, step: 2, revision: 9}).text()), 0600))
			case "damaged floor":
				must(t, os.WriteFile(lockFile, floor[:len(floor)-1], 0600))
			case "absent lock":
				must(t, os.Remove(lockFile))
			case "redirected lock", "redirected record":
				path := lockFile
				if damage == "redirected record" {
					path = jsonFile
				}
				must(t, os.Rename(path, path+".saved"))
				must(t, os.Symlink(path+".saved", path))
			case "extra link":
				must(t, os.Link(jsonFile, jsonFile+".link"))
			case "public record":
				must(t, os.Chmod(jsonFile, 0644))
			case "public lock":
				must(t, os.Chmod(lockFile, 0644))
			case "wrong owner":
				src.ledger.Node = uuid.NewString()
			}
			refuseVMStart(t, src)
			if src.Recheck(run) == nil || src.FinishRun(run, func(VMRun) error { return nil }) == nil || src.Fence(g, &fakeRuntime{}) == nil {
				t.Fatal("damaged ledger allowed operation")
			}
		})
	}
}

func TestVMGuardNeverWaitsInCallback(t *testing.T) {
	src, _, _ := vmMove(t)
	must(t, src.Adopt())
	run := startVM(t, src)
	f, e := os.OpenFile(filepath.Join(src.ledger.Dir, src.id+".lock"), os.O_RDWR, 0)
	must(t, e)
	defer f.Close()
	must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
	done := make(chan bool, 1)
	go func() {
		_, e := src.ReserveStart()
		_, checkErr := src.Outstanding()
		done <- e != nil && src.Recheck(run) != nil && checkErr != nil
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("ignored exclusive lock")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a callback waited for a writer")
	}
}

func TestVMGuardStartAndFenceRace(t *testing.T) {
	for i := 0; i < 24; i++ {
		src, _, g := vmMove(t)
		must(t, src.Adopt())
		var wg sync.WaitGroup
		begin := make(chan struct{})
		var granted [4]bool
		rt := &fakeRuntime{}
		for j := range granted {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-begin
				if j == 0 {
					granted[j] = src.Fence(g, rt) == nil
					return
				}
				_, err := src.ReserveStart()
				granted[j] = err == nil
			}()
		}
		close(begin)
		wg.Wait()
		wins := 0
		for _, x := range granted {
			if x {
				wins++
			}
		}
		if wins != 1 || rt.quarantined != granted[0] {
			t.Fatal("fence and concurrent starts did not have one winner", granted)
		}
		refuseVMStart(t, src)
	}
}

func TestVMGuardCheckStoppedIntent(t *testing.T) {
	src, dst, g := vmMove(t)
	g.Digest = ""
	if src.CheckStoppedIntent(g) == nil || dst.CheckStoppedIntent(g) == nil {
		t.Fatal("accepted an unregistered owner")
	}
	must(t, src.Adopt())
	wrong := testVM(t, src.ledger, src.id, 3)
	if wrong.CheckStoppedIntent(g) == nil {
		t.Fatal("changed binding")
	}
	for _, change := range []func(*Grant){
		func(g *Grant) { g.Epoch-- }, func(g *Grant) { g.Epoch++ },
		func(g *Grant) { g.VM = false }, func(g *Grant) { g.KeepStopped = false },
		func(g *Grant) { g.Digest = strings.Repeat("11", 32) },
		func(g *Grant) { g.Source = uuid.NewString() },
		func(g *Grant) { g.Workload = uuid.NewString() },
	} {
		q := g
		change(&q)
		if src.CheckStoppedIntent(q) == nil {
			t.Fatal("accepted a changed intent")
		}
	}
	must(t, src.CheckStoppedIntent(g))
	phase, epoch, receipt, err := src.ledger.Inspect(src.id)
	must(t, err)
	if phase != "owner" || epoch != 1 || receipt != (Grant{}) {
		t.Fatal("preflight changed ownership")
	}
	run := startVM(t, src)
	if src.CheckStoppedIntent(g) == nil {
		t.Fatal("accepted a pending start")
	}
	must(t, src.Recheck(run))
	must(t, src.FinishRun(run, func(VMRun) error { return nil }))
	for _, fail := range []bool{true, false} {
		if err := src.Fence(g, &fakeRuntime{fail: fail}); (err != nil) != fail {
			t.Fatal("unexpected quarantine result")
		}
		must(t, src.CheckStoppedIntent(g))
		other := g
		other.Transaction = uuid.NewString()
		if src.CheckStoppedIntent(other) == nil {
			t.Fatal("changed transaction while fenced")
		}
		refuseVMStart(t, src)
	}
}

func TestVMGuardFenceInactive(t *testing.T) {
	src, dst, g := vmMove(t)
	g.Digest = ""
	checks := 0
	verified := func() error {
		checks++
		// A launch checks the same non-blocking ledger lock.
		if _, err := src.ReserveStart(); err == nil {
			t.Error("admitted a concurrent launch")
		}
		return nil
	}
	must(t, src.Adopt())
	run := startVM(t, src)
	if src.FenceInactive(g, verified) == nil || dst.FenceInactive(g, verified) == nil || checks != 0 {
		t.Fatal("ignored pending start or host identity")
	}
	must(t, src.FinishRun(run, func(VMRun) error { return nil }))
	reject := func() error { return ErrAuthority }
	if src.FenceInactive(g, nil) == nil || src.FenceInactive(g, reject) == nil {
		t.Fatal("missing proof")
	}
	run = startVM(t, src)
	must(t, src.FinishRun(run, func(VMRun) error { return nil }))
	must(t, src.FenceInactive(g, verified))
	refuseVMStart(t, src)
	must(t, src.FenceInactive(g, verified))
	other := g
	other.Transaction = uuid.NewString()
	if src.FenceInactive(other, verified) == nil || src.FenceInactive(g, reject) == nil || checks != 2 {
		t.Fatal("changed intent or missing proof on replay")
	}
	must(t, src.WithFenced(g, diskOK))
	refuseVMStart(t, dst)

	old, _, pending := vmMove(t)
	pending.Digest = ""
	must(t, old.Adopt())
	if old.Fence(pending, &fakeRuntime{fail: true}) == nil || old.FenceInactive(pending, diskOK) == nil {
		t.Fatal("skipped recovery of an external quarantine")
	}
	refuseVMStart(t, old)
}

func TestVMGuardRecoveryRequiresExactPosition(t *testing.T) {
	src, dst, g := vmMove(t)
	reject := func(v VMGuard, offer Grant) {
		t.Helper()
		if v.CheckStoppedRecovery(offer) == nil {
			t.Fatal("unverified recovery position")
		}
	}
	reject(src, g)
	reject(dst, g)
	must(t, src.Adopt())
	reject(src, g)
	if src.Fence(g, &fakeRuntime{fail: true}) == nil {
		t.Fatal("expected interrupted quarantine")
	}
	reject(src, g)
	must(t, src.Fence(g, &fakeRuntime{}))
	must(t, src.CheckStoppedRecovery(g))
	reject(dst, g)
	must(t, dst.Prepare(g, &fakeRuntime{}))
	must(t, dst.CheckStoppedRecovery(g))
	for _, change := range []func(*Grant){
		func(g *Grant) { g.Transaction = uuid.NewString() },
		func(g *Grant) { g.VM = false },
		func(g *Grant) { g.KeepStopped = false },
		func(g *Grant) { g.Digest = "" },
		func(g *Grant) { g.Epoch++ },
		func(g *Grant) { g.Destination = uuid.NewString() },
	} {
		altered := g
		change(&altered)
		reject(src, altered)
		reject(dst, altered)
	}
	for _, v := range []VMGuard{src, dst} {
		reject(testVM(t, v.ledger, v.id, 9), g)
		refuseVMStart(t, v)
	}
	_, err := src.Relinquish(g.Destination, g, diskOK)
	must(t, err)
	must(t, src.CheckStoppedRecovery(g))
	must(t, dst.Accept(g.Source, g, diskOK))
	must(t, dst.CheckStoppedRecovery(g))
	must(t, src.ConfirmActivation(g))
	other := g
	other.Digest = strings.Repeat("cd", 32)
	for _, v := range []VMGuard{src, dst} {
		before, err := v.ledger.readRecord(v.id)
		must(t, err)
		reject(v, other)
		must(t, v.CheckStoppedRecovery(g))
		after, err := v.ledger.readRecord(v.id)
		must(t, err)
		if before != after {
			t.Fatal("recovery check changed the ledger")
		}
	}
	run := startVM(t, dst)
	reject(dst, g)
	must(t, dst.Recheck(run))
	refuseVMStart(t, src)
}
