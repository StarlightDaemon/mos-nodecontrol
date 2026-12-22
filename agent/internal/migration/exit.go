package migration

import (
	"context"
	"encoding/hex"
	"os"
	"syscall"
	"time"
)

// StoppedCandidate is only a review reference. It cannot release a hold.
// An attempt that reached admission requires recorded process exit first.
func (v VMGuard) StoppedCandidate() (VMRun, error) {
	var r VMRun
	w := v.writer()
	w.try = true
	e := w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.VMNative == "" || a.VMAdmitted && !a.VMExited {
			return ErrAuthority
		}
		r = a.run()
		return nil
	})
	if e != nil {
		return VMRun{}, ErrAuthority
	}
	return r, nil
}

// VMWatch connects one observed process lifetime to an admitted launch.
// Its caller must hold the matching kernel process handle. A recorded
// process exit is independent of both the hook notifications and the
// later check of the stopped guest, volume and permissions.
type VMWatch struct {
	guard   VMGuard
	run     VMRun
	binding string
}

func (VMWatch) String() string     { return "[local VM process watch]" }
func (w VMWatch) GoString() string { return w.String() }

// WatchNative only attaches to the same boot, hypervisor invocation and
// active domain ID previously admitted by the two start callbacks.
func (v VMGuard) WatchNative(binding [32]byte) (VMWatch, error) {
	if binding == ([32]byte{}) {
		return VMWatch{}, ErrAuthority
	}
	key := hex.EncodeToString(binding[:])
	var run VMRun
	w := v.writer()
	w.try = true
	err := w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" && a.Phase != liveSending || a.VMNative != key || !a.VMAdmitted || a.VMExited {
			return ErrAuthority
		}
		run = a.run()
		return nil
	})
	if err != nil {
		return VMWatch{}, ErrAuthority
	}
	return VMWatch{v, run, key}, nil
}

// RecordExit commits only the fact that the admitted process exited.
// It cannot enable a new start. The verifier must check the retained
// handle without waiting, while the revision is still current.
func (watch VMWatch) RecordExit(exited func() error) error {
	return watch.recordExit(nil, exited)
}

// RecordObservedExit retains the original kernel reference through a short
// conflict with another operation. Only lock acquisition may wait. Never
// replay a check, a write or an uncertain result. Launch callbacks never
// use this path.
func (watch VMWatch) RecordObservedExit(parent context.Context, exited func() error) error {
	if parent == nil || parent.Err() != nil {
		return ErrAuthority
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	return watch.recordExit(ctx, exited)
}

func (watch VMWatch) recordExit(ctx context.Context, exited func() error) error {
	if exited == nil || watch.run == (VMRun{}) || !validVMBinding(watch.binding) {
		return ErrAuthority
	}
	w := watch.guard.writer()
	w.try = true
	w.exitWait = ctx
	return w.edit(watch.guard.id, func(a *authority) error {
		if !a.matchesWatch(watch.run) || a.VMNative != watch.binding ||
			!a.VMAdmitted || a.VMExited || ctx != nil && ctx.Err() != nil {
			return ErrAuthority
		}
		if exited() != nil || ctx != nil && ctx.Err() != nil {
			return ErrAuthority
		}
		a.VMExited = true
		return nil
	})
}

func lockForExit(ctx context.Context, lock *os.File) error {
	// Pin the original lock, including across waits. Reopening by name
	// could join a replacement lock and lose serialization with its owner.
	for delay := 10 * time.Millisecond; ctx.Err() == nil; delay = min(2*delay, 100*time.Millisecond) {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			held, e := lock.Stat()
			current, e2 := os.Lstat(lock.Name())
			if e != nil || e2 != nil || !os.SameFile(held, current) || !privateFile(lock) || ctx.Err() != nil {
				return ErrAuthority
			}
			return nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			return ErrAuthority
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ErrAuthority
		case <-timer.C:
		}
	}
	return ErrAuthority
}
