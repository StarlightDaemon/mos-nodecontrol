package migration

import "encoding/hex"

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
	if exited == nil || watch.run == (VMRun{}) || !validVMBinding(watch.binding) {
		return ErrAuthority
	}
	w := watch.guard.writer()
	w.try = true
	return w.edit(watch.guard.id, func(a *authority) error {
		if !a.matchesWatch(watch.run) || a.VMNative != watch.binding ||
			!a.VMAdmitted || a.VMExited || exited() != nil {
			return ErrAuthority
		}
		a.VMExited = true
		return nil
	})
}
