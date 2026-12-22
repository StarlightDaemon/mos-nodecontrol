package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Signal after the first failed nonblocking lock, without assuming that
// the scheduler runs a particular goroutine first.
type exitWaiting struct {
	context.Context
	once sync.Once
	wait chan struct{}
}

func (c *exitWaiting) Done() <-chan struct{} {
	c.once.Do(func() { close(c.wait) })
	return c.Context.Done()
}

func lockObservedVM(t *testing.T) (VMGuard, VMWatch, *os.File) {
	t.Helper()
	v, _, _ := vmMove(t)
	must(t, v.Adopt())
	binding := [32]byte{1, 6}
	good := func() error { return nil }
	must(t, v.PrepareNative(binding, good))
	must(t, v.AdmitNative(binding, good))
	watch, err := v.WatchNative(binding)
	must(t, err)
	lock, err := os.OpenFile(filepath.Join(v.ledger.Dir, v.id+".lock"), os.O_RDWR, 0)
	must(t, err)
	t.Cleanup(func() { lock.Close() })
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	return v, watch, lock
}

func TestObservedExitWaitsOnlyForOriginalLock(t *testing.T) {
	for _, kind := range []string{"released", "cancel", "replaced", "permissions", "stale", "verification", "cancel in verifier"} {
		t.Run(kind, func(t *testing.T) {
			v, watch, f := lockObservedVM(t)
			base, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx := &exitWaiting{Context: base, wait: make(chan struct{})}
			calls := 0
			verify := func() error {
				calls++
				if kind == "verification" {
					return syscall.EWOULDBLOCK
				}
				if kind == "cancel in verifier" {
					cancel()
				}
				return nil
			}
			// The ordinary immediate API and callback path cannot queue behind a writer.
			if watch.RecordExit(verify) == nil || calls != 0 {
				t.Fatal("ordinary call waited or recorded")
			}
			if kind == "stale" {
				watch.run.Attempt = "stale"
			}
			done := make(chan error, 1)
			go func() { done <- watch.recordExit(ctx, verify) }()
			select {
			case <-ctx.wait:
			case e := <-done:
				t.Fatal("no contention observed", e)
			case <-base.Done():
				t.Fatal("never tried the original lock")
			}
			switch kind {
			case "cancel":
				cancel()
			case "replaced":
				must(t, os.Rename(f.Name(), f.Name()+".retained"))
				raw, e := os.ReadFile(f.Name() + ".retained")
				must(t, e)
				must(t, os.WriteFile(f.Name(), raw, 0600))
			case "permissions":
				must(t, f.Chmod(0644))
			}
			must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_UN))
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("wait did not finish")
			}
			if kind == "permissions" {
				must(t, f.Chmod(0600))
			}
			if kind == "released" {
				must(t, err)
				review, e := v.StoppedCandidate()
				if calls != 1 || e != nil || review.Attempt != watch.run.Attempt || review.Revision != watch.run.Revision+1 {
					t.Fatal("lost original exit or repeated verifier", e, calls)
				}
				if v.FinishRun(watch.run, func(VMRun) error { return nil }) == nil {
					t.Fatal("stale approval released hold")
				}
				refuseVMStart(t, v)
				return
			}
			want := 0
			if kind == "verification" || kind == "cancel in verifier" {
				want = 1
			}
			if err == nil || calls != want {
				t.Fatal("ambiguous exit or verifier replay", err, calls)
			}
			if _, e := v.StoppedCandidate(); e == nil {
				t.Fatal("attempt can now be released")
			}
			refuseVMStart(t, v)
		})
	}
}

func TestObservedExitContextBounds(t *testing.T) {
	v, watch, f := lockObservedVM(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	calls := 0
	good := func() error { calls++; return nil }
	if !errors.Is(watch.RecordObservedExit(ctx, good), ErrAuthority) || ctx.Err() == nil || calls != 0 {
		t.Fatal("failed to bound lock wait")
	}
	must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_UN))
	for _, bad := range []context.Context{ctx, nil} {
		if watch.RecordObservedExit(bad, good) == nil || calls != 0 {
			t.Fatal("cancelled or absent context accepted")
		}
	}
	if _, e := v.StoppedCandidate(); e == nil {
		t.Fatal("timeout released hold")
	}
	must(t, watch.RecordObservedExit(t.Context(), good))
	if calls != 1 || watch.RecordObservedExit(t.Context(), good) == nil || calls != 1 {
		t.Fatal("duplicate exit verifier")
	}
	refuseVMStart(t, v)
}
