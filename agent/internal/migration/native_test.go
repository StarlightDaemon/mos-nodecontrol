package migration

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestNativeStartTwoDurableCheckpoints(t *testing.T) {
	v, _, g := vmMove(t)
	binding := [32]byte{2}
	other := [32]byte{3}
	ok := func() error { return nil }
	changed := func() error { return errors.New("changed disk") }
	must(t, v.Adopt())
	if v.PrepareNative(binding, nil) == nil || v.PrepareNative([32]byte{}, ok) == nil || v.PrepareNative(binding, changed) == nil || v.AdmitNative(binding, ok) == nil {
		t.Fatal("missing preflight")
	}
	for i := 0; i < 2; i++ {
		must(t, v.PrepareNative(binding, ok))
		before, err := v.Outstanding()
		must(t, err)
		if before == (VMRun{}) || v.Fence(g, &fakeRuntime{}) == nil || v.PrepareNative(binding, ok) == nil || v.AdmitNative(other, ok) == nil ||
			v.AdmitNative(binding, nil) == nil || v.AdmitNative(binding, changed) == nil {
			t.Fatal("unbound or competing launch")
		}
		// A fresh helper sees the original reservation even after failed retries.
		fresh := testVM(t, v.ledger, v.id, 1)
		must(t, fresh.AdmitNative(binding, ok))
		after, err := fresh.Outstanding()
		must(t, err)
		if after.Attempt != before.Attempt || after.Revision != before.Revision+1 || v.AdmitNative(binding, ok) == nil || v.Fence(g, &fakeRuntime{}) == nil {
			t.Fatal("admission did not advance exactly once")
		}
		finish := func(VMRun) error { return nil }
		if v.FinishRun(before, finish) == nil || v.FinishRun(after, nil) == nil {
			t.Fatal("stale or missing exit proof")
		}
		if v.FinishRun(after, finish) == nil {
			t.Fatal("no exit evidence")
		}
		watch, err := v.WatchNative(binding)
		must(t, err)
		must(t, watch.RecordExit(ok))
		exited, err := v.Outstanding()
		must(t, err)
		must(t, v.FinishRun(exited, finish))
	}
	run := startVM(t, v)
	if v.AdmitNative(binding, ok) == nil {
		t.Fatal("generic start admitted as native")
	}
	must(t, v.FinishRun(run, func(VMRun) error { return nil }))
	must(t, v.Fence(g, &fakeRuntime{}))
	if v.PrepareNative(binding, ok) == nil || v.AdmitNative(binding, ok) == nil {
		t.Fatal("native start crossed a fence")
	}
}

func TestNativeStartCompetingCallbacks(t *testing.T) {
	v, _, _ := vmMove(t)
	must(t, v.Adopt())
	for _, op := range []func([32]byte, func() error) error{v.PrepareNative, v.AdmitNative} {
		entered := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		binding := [32]byte{1}
		go func() { done <- op(binding, func() error { close(entered); <-release; return nil }) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("callback never entered the disk check")
		}
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if op(binding, func() error { t.Error("reached competing disk check"); return nil }) == nil {
					t.Error("competing approval")
				}
			}()
		}
		finished := make(chan struct{})
		go func() { wg.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			close(release)
			<-done
			<-finished
			t.Fatal("start waited on a held lock")
		}
		close(release)
		must(t, <-done)
	}
}
