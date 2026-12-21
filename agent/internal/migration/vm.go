package migration

import (
	"encoding/hex"

	"github.com/google/uuid"
)

// Version 3 binds a local VM definition and its launch reservation. A binary
// that only understands container ownership must refuse the whole record.
const vmVersion = 3

func validVMBinding(binding string) bool {
	var digest [32]byte
	if len(binding) != hex.EncodedLen(len(digest)) {
		return false
	}
	_, e := hex.Decode(digest[:], []byte(binding))
	return e == nil && digest != ([32]byte{}) && hex.EncodeToString(digest[:]) == binding
}

func (a authority) validRuntime() bool {
	if a.VMBinding == "" {
		return !a.Transfer.VM && a.VMRevision == 0 && a.VMRun == "" && a.Version == a.Transfer.recordVersion()
	}
	return a.Version == vmVersion && validVMBinding(a.VMBinding) && a.VMRevision > 0 &&
		(a.Transfer == (Grant{}) || a.Transfer.VM && a.Transfer.KeepStopped) &&
		(a.VMRun == "" || a.Phase == "owner" && validID(a.VMRun))
}

// VMGuard protects one independently verified local registration. Each side
// binds its own disk and domain facts. The transfer digest must separately
// cover the portable definition and disk contents. No wire or hook entry
// point is enabled by constructing a guard.
type VMGuard struct {
	ledger  Ledger
	id      string
	binding string
}

// BindVM takes a digest recomputed from trusted local observations. A peer
// must never choose the local binding or supply the start decision.
func (l Ledger) BindVM(workload string, digest [32]byte) (VMGuard, error) {
	if !validID(workload) || !validID(l.Node) || digest == ([32]byte{}) {
		return VMGuard{}, ErrAuthority
	}
	return VMGuard{l, workload, hex.EncodeToString(digest[:])}, nil
}

func (v VMGuard) writer() writer {
	return writer{Ledger: v.ledger, vm: v.binding}
}

// Adopt is only for a new, verified stopped registration under exclusion
// from native starts. A missing record during recovery never permits adoption.
func (v VMGuard) Adopt() error { return v.writer().adopt(v.id) }

// VMRun identifies a single start attempt. It is local recovery state and
// carries no permission on its own. Do not return it through the peer API.
type VMRun struct {
	Node, Workload, Attempt string
	Epoch, Revision         uint64
}

func (a authority) run() VMRun {
	if a.VMRun == "" {
		return VMRun{}
	}
	return VMRun{a.Node, a.Workload, a.VMRun, a.Epoch, a.VMRevision}
}

// ReserveStart persists the reservation before allowing an attempted start.
// The same file lock protects the initial fencing transition. Never wait on
// a lock in a native callback, as its holder may be checking native state.
func (v VMGuard) ReserveStart() (VMRun, error) {
	attempt, err := uuid.NewRandom()
	if err != nil {
		return VMRun{}, ErrAuthority
	}
	w := v.writer()
	w.try = true
	var run VMRun
	err = w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.VMRun != "" {
			return ErrAuthority
		}
		a.VMRun = attempt.String()
		run = a.run()
		run.Revision++ // the successful edit advances the durable revision
		return nil
	})
	if err != nil {
		return VMRun{}, ErrAuthority
	}
	return run, nil
}

// Recheck is for later stages of that same launch, never a new launch.
// The reservation remains in force until a separate stopped proof.
func (v VMGuard) Recheck(run VMRun) error {
	if run == (VMRun{}) {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.run() != run {
			return ErrAuthority
		}
		return nil
	})
}

// Outstanding retrieves a reservation after a helper restart. An empty
// result is meaningful only on a successful lookup of the bound record.
func (v VMGuard) Outstanding() (VMRun, error) {
	var run VMRun
	err := v.writer().edit(v.id, func(a *authority) error {
		if a.Epoch == 0 {
			return ErrAuthority
		}
		run = a.run()
		return nil
	})
	if err != nil {
		return VMRun{}, err
	}
	return run, nil
}

// FinishRun runs outside the native callback. The trusted local verifier
// must prove the exact guest is stopped and no launch can still complete.
// Timeouts, a dropped connection and a stale release notification are not
// proof. A failed verification keeps the reservation, including after reboot.
func (v VMGuard) FinishRun(run VMRun, stopped func(VMRun) error) error {
	if run == (VMRun{}) || stopped == nil {
		return ErrAuthority
	}
	return v.writer().edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.run() != run || stopped(run) != nil {
			return ErrAuthority
		}
		a.VMRun = ""
		return nil
	})
}

// Only an explicitly stopped transfer can use this protocol. A live move
// needs a separate handover of execution and disk write authority.
func (v VMGuard) accepts(g Grant) bool {
	return g.Workload == v.id && g.VM && g.KeepStopped && validVMBinding(v.binding)
}

func (v VMGuard) Fence(g Grant, r Runtime) error {
	if !v.accepts(g) || r == nil {
		return ErrAuthority
	}
	return v.writer().fence(g, r)
}

// ValidVMIntent is the digest-free intent recorded before producing a
// stopped VM artifact. A container or a request to start is never eligible.
func (g Grant) ValidVMIntent() bool {
	return g.VM && g.KeepStopped && g.Digest == "" && g.validMove()
}

// WithFenced holds the source ledger for one bounded disk observation or
// read. A caller must also hold native writer exclusion. Never call back
// into the same ledger from fn.
func (v VMGuard) WithFenced(g Grant, fn func() error) error {
	if !v.accepts(g) || !g.ValidVMIntent() || g.Source != v.ledger.Node || fn == nil {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.Phase != "fenced" || a.Transfer != g || a.VMRun != "" {
			return ErrAuthority
		}
		return fn()
	})
}
func (v VMGuard) Prepare(g Grant, r Runtime) error {
	if !v.accepts(g) || r == nil {
		return ErrAuthority
	}
	return v.writer().prepare(g, r)
}
func (v VMGuard) Relinquish(preparedBy string, g Grant) (Grant, error) {
	if !v.accepts(g) {
		return Grant{}, ErrAuthority
	}
	return v.writer().relinquish(preparedBy, g)
}
func (v VMGuard) Accept(authenticatedSource string, g Grant) error {
	if !v.accepts(g) {
		return ErrAuthority
	}
	return v.writer().accept(authenticatedSource, g)
}
func (v VMGuard) ConfirmActivation(g Grant) error {
	if !v.accepts(g) {
		return ErrAuthority
	}
	return v.writer().confirmActivation(g)
}
