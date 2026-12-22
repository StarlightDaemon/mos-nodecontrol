package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/google/uuid"
)

// Version 3 binds a local VM definition and its launch reservation. A binary
// that only understands container ownership must refuse the whole record.
const vmVersion = 3

// Earlier readers cannot honor a protected VM move. In particular, a
// stopped receipt may outlast the worker and become the next source.
const vmProtectedVersion = 8

func (a authority) vmRecordVersion() int {
	if a.Live != (liveRecord{}) {
		return a.Live.Receipt.Plan.recordVersion()
	}
	if a.Origin != (liveReceipt{}) {
		return a.Origin.Plan.recordVersion()
	}
	if a.Transfer.ProtectedVM {
		return vmProtectedVersion
	}
	return vmVersion
}

func (g Grant) stoppedVM() bool {
	return g.VM && g.KeepStopped && !g.ProtectedLXC && !g.ProtectedCompose
}

func validVMBinding(binding string) bool {
	var digest [32]byte
	if len(binding) != hex.EncodedLen(len(digest)) {
		return false
	}
	_, e := hex.Decode(digest[:], []byte(binding))
	return e == nil && digest != ([32]byte{}) && hex.EncodeToString(digest[:]) == binding
}

func (a authority) validRuntime() bool {
	if a.VMImported && (a.Origin == (liveReceipt{}) || !a.VMAdmitted) {
		return false
	}
	if a.liveVersion() && a.VMBinding == "" {
		return false
	}
	if a.VMExited && !a.VMAdmitted {
		return false
	}
	if a.VMNative != "" {
		if !validVMBinding(a.VMNative) || a.VMRun == "" || a.VMBinding == "" {
			return false
		}
	} else if a.VMAdmitted {
		return false
	}
	if a.VMReturn != "" && (a.Phase != "prepared" || a.VMBinding == "" || !validVMBinding(a.VMReturn)) {
		return false
	}
	if a.VMBinding == "" {
		return !a.Transfer.VM && !a.Transfer.ProtectedVM && a.VMRevision == 0 && a.VMRun == "" && a.Version == a.Transfer.recordVersion()
	}
	return a.Version == a.vmRecordVersion() &&
		validVMBinding(a.VMBinding) && a.VMRevision > 0 &&
		(a.Transfer == (Grant{}) || a.Transfer.stoppedVM()) &&
		(a.VMRun == "" || (a.Phase == "owner" || a.Phase == liveSending) && validID(a.VMRun))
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
	return v.reserveStart("", nil)
}

func (v VMGuard) reserveStart(native string, verify func() error) (VMRun, error) {
	attempt, err := uuid.NewRandom()
	if err != nil {
		return VMRun{}, ErrAuthority
	}
	w := v.writer()
	w.try = true
	var run VMRun
	err = w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.VMRun != "" || verify != nil && verify() != nil {
			return ErrAuthority
		}
		a.VMRun = attempt.String()
		a.VMNative = native
		run = a.run()
		run.Revision++ // the successful edit advances the durable revision
		return nil
	})
	if err != nil {
		return VMRun{}, ErrAuthority
	}
	return run, nil
}

// PrepareNative is the first, synchronous native start checkpoint. Binding
// covers this boot, hypervisor process and active domain ID. Verify checks
// the registration again under the lock, without calling the hypervisor.
func (v VMGuard) PrepareNative(binding [32]byte, verify func() error) error {
	if binding == ([32]byte{}) || verify == nil {
		return ErrAuthority
	}
	_, err := v.reserveStart(hex.EncodeToString(binding[:]), verify)
	return err
}

// AdmitNative must follow a successful PrepareNative for this exact
// invocation. Consume the admission before QEMU can be launched. No
// callback, including an error or release, clears the outstanding run.
func (v VMGuard) AdmitNative(binding [32]byte, verify func() error) error {
	if binding == ([32]byte{}) || verify == nil {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.VMRun == "" || a.VMAdmitted ||
			a.VMNative != hex.EncodeToString(binding[:]) || verify() != nil {
			return ErrAuthority
		}
		a.VMAdmitted = true
		return nil
	})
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
	w := v.writer()
	w.try = true
	err := w.edit(v.id, func(a *authority) error {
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
// Before admission, cancelling a verified stopped attempt invalidates any
// later start callback under this same lock. After admission, require the
// independent exit observation in addition to the stopped proof.
func (v VMGuard) FinishRun(run VMRun, stopped func(VMRun) error) error {
	if run == (VMRun{}) || stopped == nil {
		return ErrAuthority
	}
	return v.writer().edit(v.id, func(a *authority) error {
		if a.Phase != "owner" || a.run() != run || a.VMAdmitted && !a.VMExited || stopped(run) != nil {
			return ErrAuthority
		}
		a.VMRun = ""
		a.VMNative = ""
		a.VMAdmitted = false
		a.VMExited = false
		a.VMImported = false
		// An independently verified stop ends the original attempt.
		// Its cancellation cannot serve as evidence for a later run.
		if a.Live.Declined {
			a.Live = liveRecord{}
		}
		return nil
	})
}

// Only an explicitly stopped transfer can use this protocol. A live move
// needs a separate handover of execution and disk write authority.
func (v VMGuard) accepts(g Grant) bool {
	return g.Workload == v.id && g.stoppedVM() && validVMBinding(v.binding)
}

func (v VMGuard) Fence(g Grant, r Runtime) error {
	if !v.accepts(g) || r == nil {
		return ErrAuthority
	}
	return v.writer().fence(g, r)
}

// CheckStoppedIntent is a read-only precondition under the registered
// binding. It never adopts a missing owner or releases a reservation. A
// partially completed fence may only continue its exact original intent.
func (v VMGuard) CheckStoppedIntent(g Grant) error {
	if !v.accepts(g) || !g.ValidVMIntent() || g.Source != v.ledger.Node {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.VMRun == "" && (a.Phase == "owner" && g.Epoch-1 == a.Epoch && a.permitsStorage(g) ||
			(a.Phase == "fencing" || a.Phase == "fenced") && a.Transfer == g) {
			return nil
		}
		return ErrAuthority
	})
}

// CheckStoppedRecovery confirms an existing binding for a measured move.
// A received VM may already be the owner when its acknowledgement was
// lost. Never use that fact to release an outstanding start reservation.
func (v VMGuard) CheckStoppedRecovery(g Grant) error {
	if !v.accepts(g) || !g.valid() {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.VMRun != "" {
			return ErrAuthority
		}
		switch v.ledger.Node {
		case g.Source:
			if a.Phase == "fenced" && a.Transfer == g.intent() ||
				a.Phase == "relinquished" && a.Transfer == g && !a.RetainedRemoved {
				return nil
			}
		case g.Destination:
			if (a.Phase == "prepared" || a.Phase == "owner") && a.Transfer == g {
				return nil
			}
		}
		return ErrAuthority
	})
}

// FenceInactive applies only to an already stopped, registered guest.
// The caller holds native writer exclusion and ensures every future launch
// passes this ledger. There is no external side effect or shutdown to
// perform. Publish start denial in one edit after the final local check.
// A partially executed external quarantine needs its original recovery path.
func (v VMGuard) FenceInactive(g Grant, verify func() error) error {
	if !v.accepts(g) || !g.ValidVMIntent() || g.Source != v.ledger.Node || verify == nil {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.edit(v.id, func(a *authority) error {
		if a.VMRun != "" || g.Epoch-1 != a.Epoch {
			return ErrAuthority
		}
		if a.Phase == "fenced" && a.Transfer == g {
			return verify()
		}
		if a.Phase != "owner" || !a.permitsStorage(g) || verify() != nil {
			return ErrAuthority
		}
		a.Transfer = g
		a.Origin = liveReceipt{}
		a.Phase = "fenced"
		return nil
	})
}

// ValidVMIntent is the digest-free intent recorded before producing a
// stopped VM artifact. A container or a request to start is never eligible.
func (g Grant) ValidVMIntent() bool {
	return g.stoppedVM() && g.Digest == "" && g.validMove()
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
	w := v.writer()
	w.try = true
	return w.prepare(g, r)
}

type previousVM struct {
	binding string
	grant   Grant
}

// Bind a prepared return to the earlier grant even on a crash retry.
// Store only this digest until acceptance. The ledger floor covers it.
func (p *previousVM) digest() string {
	if p == nil {
		return ""
	}
	raw, _ := json.Marshal(struct {
		Binding  string
		Previous Grant
	}{p.binding, p.grant})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (w writer) matchesBinding(a authority) bool {
	if prev := w.liveReturn; prev != nil {
		if w.returning != nil || a.Epoch == 0 {
			return false
		}
		if a.VMBinding == w.vm {
			return (a.Phase == liveIncoming || a.Phase == liveCancelled) && a.Live.Prior == prev.digest()
		}
		return a.VMBinding == prev.binding && a.Phase == liveSent && a.Live.Confirmed && a.Live.Receipt == prev.receipt
	}
	if w.returning == nil {
		return a.Epoch == 0 || a.VMBinding == w.vm
	}
	// The only replay on the new binding is the same prepared operation.
	// prepare compares every grant field before accepting that replay.
	if a.VMBinding == w.vm {
		return a.Phase == "prepared"
	}
	return a.Phase == "relinquished" && a.ActivationConfirmed && !a.RetainedRemoved &&
		a.VMBinding == w.returning.binding && a.Transfer == w.returning.grant
}

// PrepareReturn permits a different inode only on a direct return to the
// exact verified, retained registration. Never rewrite the old disk or
// allow a missing ledger to turn a return into an initial preparation.
func (v VMGuard) PrepareReturn(old VMGuard, previous, g Grant, r Runtime) error {
	if r == nil || !v.accepts(g) || !old.accepts(previous) || !previous.valid() ||
		old.ledger != v.ledger || old.id != v.id || old.binding == v.binding ||
		previous.Source != g.Destination || previous.Destination != g.Source ||
		previous.Epoch+1 != g.Epoch || previous.Transaction == g.Transaction {
		return ErrAuthority
	}
	w := v.writer()
	w.returning = &previousVM{old.binding, previous}
	w.try = true
	return w.prepare(g, r)
}

// Relinquish checks the source disk inside the final locked transition.
// A committed grant can be retransmitted unchanged without another copy.
func (v VMGuard) Relinquish(preparedBy string, g Grant, verify func() error) (Grant, error) {
	if !v.accepts(g) {
		return Grant{}, ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.relinquish(preparedBy, g, verify)
}

// Accept rechecks the installed disk under the same lock as the decision.
func (v VMGuard) Accept(authenticatedSource string, g Grant, verify func() error) error {
	if !v.accepts(g) {
		return ErrAuthority
	}
	w := v.writer()
	w.try = true
	return w.accept(authenticatedSource, g, verify)
}
func (v VMGuard) ConfirmActivation(g Grant) error {
	if !v.accepts(g) {
		return ErrAuthority
	}
	return v.writer().confirmActivation(g)
}
