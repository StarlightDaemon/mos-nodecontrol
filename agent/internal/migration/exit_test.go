package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNativeExitNeedsExactAttemptAndSubsequentStopProof(t *testing.T) {
	v, _, g := vmMove(t)
	must(t, v.Adopt())
	key := [32]byte{19}
	other := [32]byte{20}
	good := func() error { return nil }
	failed := func() error { return errors.New("observation lost") }
	stopped := func(VMRun) error { return nil }
	var prior VMWatch
	for round := 0; round < 2; round++ {
		must(t, v.PrepareNative(key, good))
		if _, err := v.WatchNative(key); err == nil {
			t.Fatal("watched an unadmitted launch")
		}
		must(t, v.AdmitNative(key, good))
		run, err := v.Outstanding()
		must(t, err)
		if _, err := v.WatchNative(other); err == nil {
			t.Fatal("other process accepted")
		}
		watch, err := v.WatchNative(key)
		must(t, err)
		b, _ := json.Marshal(watch)
		line := fmt.Sprintf("%v %#v %s", watch, watch, b)
		if strings.Contains(line, v.id) || strings.Contains(line, run.Attempt) || strings.Contains(line, v.ledger.Dir) {
			t.Fatal("watch leaked")
		}
		if prior.RecordExit(good) == nil || watch.RecordExit(nil) == nil || watch.RecordExit(failed) == nil || v.FinishRun(run, stopped) == nil {
			t.Fatal("unobserved exit")
		}
		must(t, watch.RecordExit(good))
		if watch.RecordExit(good) == nil || v.FinishRun(run, stopped) == nil || v.Fence(g, &fakeRuntime{}) == nil {
			t.Fatal("an exit changed permissions")
		}
		fresh := testVM(t, v.ledger, v.id, 1)
		after, err := fresh.Outstanding()
		must(t, err)
		if after.Revision != run.Revision+1 || after.Attempt != run.Attempt ||
			fresh.FinishRun(after, func(VMRun) error { return failed() }) == nil {
			t.Fatal("invalid state after exit")
		}
		if _, err := fresh.WatchNative(key); err == nil {
			t.Fatal("duplicate watch after exit")
		}
		must(t, fresh.FinishRun(after, stopped))
		prior = watch
	}
}

func TestNativePrepareCanBeCancelledBeforeAdmission(t *testing.T) {
	v, _, _ := vmMove(t)
	must(t, v.Adopt())
	key := [32]byte{2}
	good := func() error { return nil }
	must(t, v.PrepareNative(key, good))
	r, err := v.Outstanding()
	must(t, err)
	must(t, v.FinishRun(r, func(VMRun) error { return nil }))
	if v.AdmitNative(key, good) == nil {
		t.Fatal("late admission survived cancellation")
	}
}

func TestExitCannotBeInsertedIntoAnUnrelatedRecord(t *testing.T) {
	for _, a := range []authority{{Version: 1}, {Version: vmVersion, VMBinding: strings.Repeat("a", 64), VMRevision: 1}} {
		if !a.validRuntime() {
			t.Fatal("fixture")
		}
		a.VMExited = true
		if a.validRuntime() {
			t.Fatal("exit without a matching admission")
		}
		a.VMAdmitted = true
		if a.validRuntime() {
			t.Fatal("exit without a matching attempt")
		}
	}
}
