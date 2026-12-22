package migration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

var ErrAuthority = errors.New("workload authority is absent, stale or conflicts with this transaction")

// Refused is ErrAuthority said in words an operator can act on: which
// cause it was and where to look. errors.Is(err, ErrAuthority) stays true,
// so nothing that tests for the refusal changes.
func Refused(reason string) error { return refusal(reason) }

type refusal string

func (r refusal) Error() string        { return string(r) }
func (r refusal) Is(target error) bool { return target == ErrAuthority }

// Grant is carried inside an authenticated peer request. Source and destination
// must agree on every field including the digest of the prepared artifact.
type Grant struct {
	Transaction      string `json:"transaction"`
	Workload         string `json:"workload"`
	Source           string `json:"source"`
	Destination      string `json:"destination"`
	Epoch            uint64 `json:"epoch"`
	Digest           string `json:"sha256"`
	KeepStopped      bool   `json:"keep_stopped,omitempty"`
	VM               bool   `json:"virtual_machine,omitempty"`
	ProtectedLXC     bool   `json:"protected_lxc,omitempty"`
	ProtectedCompose bool   `json:"protected_compose,omitempty"`
	ProtectedVM      bool   `json:"protected_vm,omitempty"`
}

// Keep the required workload type in the signed grant. A grant for a
// protected project must never authorize a container or a VM.
func (g Grant) Protected() bool { return g.ProtectedLXC || g.ProtectedCompose || g.ProtectedVM }

func (g Grant) PreservesProtection(prior Grant) bool {
	return (!prior.ProtectedLXC || g.ProtectedLXC) && (!prior.ProtectedCompose || g.ProtectedCompose) &&
		(!prior.ProtectedVM || g.ProtectedVM)
}

func (a authority) permitsStorage(g Grant) bool {
	return g.PreservesProtection(a.Transfer) && (!a.Origin.Plan.DestinationEncrypted || g.ProtectedVM)
}

func (g Grant) validMove() bool {
	if g.ProtectedCompose && (g.KeepStopped || g.ProtectedLXC) || g.ProtectedVM && !g.VM || g.VM && !g.stoppedVM() {
		return false
	}
	return validID(g.Transaction) && validID(g.Workload) && validID(g.Source) && validID(g.Destination) && g.Source != g.Destination && g.Epoch > 1
}
func (g Grant) valid() bool {
	d, err := hex.DecodeString(g.Digest)
	return g.validMove() && err == nil && len(d) == 32
}
func (g Grant) intent() Grant { g.Digest = ""; return g }

type authority struct {
	Version             int         `json:"version"`
	Node                string      `json:"node"`
	Workload            string      `json:"workload"`
	Epoch               uint64      `json:"epoch"`
	Phase               string      `json:"phase"`
	Transfer            Grant       `json:"transfer"`
	ActivationConfirmed bool        `json:"activation_confirmed,omitempty"`
	RetainedRemoved     bool        `json:"retained_removed,omitempty"`
	VMBinding           string      `json:"vm_binding,omitempty"`
	VMRevision          uint64      `json:"vm_revision,omitempty"`
	VMRun               string      `json:"vm_run,omitempty"`
	VMReturn            string      `json:"vm_return,omitempty"`
	VMNative            string      `json:"vm_native,omitempty"`
	VMAdmitted          bool        `json:"vm_admitted,omitempty"`
	VMExited            bool        `json:"vm_exited,omitempty"`
	VMImported          bool        `json:"vm_imported,omitempty"`
	Live                liveRecord  `json:"vm_live,omitzero"`
	Origin              liveReceipt `json:"vm_origin,omitzero"`
}

// Apply the same invariants before displaying, resuming or starting. The
// source persists its next epoch in the intent first. It advances its own
// epoch only when it hands off a verified artifact.
func (a authority) validFor(node, id string) bool {
	if !a.validRuntime() || a.Node != node || a.Workload != id || a.Epoch == 0 ||
		(a.ActivationConfirmed && a.Phase != "relinquished") || (a.RetainedRemoved && !a.ActivationConfirmed) {
		return false
	}
	if a.liveVersion() {
		return a.validLive()
	}
	g := a.Transfer
	if a.Phase == "owner" && a.Epoch == 1 {
		return g == (Grant{})
	}
	if g.Workload != id {
		return false
	}
	switch a.Phase {
	case "owner", "prepared":
		return g.valid() && g.Destination == node && g.Epoch == a.Epoch
	case "fencing", "fenced":
		return g.validMove() && g.Digest == "" && g.Source == node && g.Epoch-1 == a.Epoch
	case "relinquished":
		return g.valid() && g.Source == node && g.Epoch == a.Epoch
	default:
		return false
	}
}

// An older installation must refuse a stopped transfer rather than drop
// its run-state requirement while reading a persisted grant on restart.
func (g Grant) recordVersion() int {
	if g.ProtectedCompose {
		return 7
	}
	// Versions 3 and 4 are VM records. Keep both requirements visible
	// after a restart, even to a reader that ignores unknown fields.
	if g.ProtectedLXC {
		if g.KeepStopped {
			return 6
		}
		return 5
	}
	if g.KeepStopped {
		return 2
	}
	return 1
}

func privateFile(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return false
	}
	stat := st.Sys().(*syscall.Stat_t)
	return stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

// The ledger creates private files via atomic replacement. Do not follow
// a redirected record or wait on a special file during a start check.
func (l Ledger) readRecord(id string) (authority, error) {
	f, err := os.OpenFile(filepath.Join(l.Dir, id+".json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return authority{}, err
	}
	defer f.Close()
	if !privateFile(f) {
		return authority{}, ErrAuthority
	}
	const limit = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	var a authority
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &a) != nil || !a.validFor(l.Node, id) {
		return authority{}, ErrAuthority
	}
	return a, nil
}

// Keep the durable relinquished phase readable by older installations.
func (a authority) observedPhase() string {
	if a.Phase == "relinquished" && a.ActivationConfirmed {
		if a.RetainedRemoved {
			return "cleaned"
		}
		return "transferred"
	}
	return a.Phase
}

// Ledger is the local authority component. Its directory must be persistent,
// private and independent of the plugin installation. Missing or invalid
// records always deny a start. Provisioning and adoption are out-of-band.
type Ledger struct{ Dir, Node string }

// Runtime operations must be idempotent. Quarantine must stop execution via
// *every* normal start path and verify the source stopped before returning.
// Prepare verifies an inert destination and the artifact digest. Both leave the workload stopped until the destination accepts ownership.
type Runtime interface {
	Quarantine(Grant) error
	Prepare(Grant) error
}

func (l Ledger) edit(id string, fn func(*authority) error) error {
	return writer{Ledger: l}.edit(id, fn)
}

// The unbound writer is for the original container protocols. A VM record
// always requires its own local binding, including during retries.
type writer struct {
	Ledger
	vm         string
	try        bool
	exitWait   context.Context // only the independent exit observer may wait
	enroll     bool
	returning  *previousVM
	liveReturn *priorLive
}

func (l writer) edit(id string, fn func(*authority) error) error {
	if !validID(id) || !validID(l.Node) || (l.vm != "" && !validVMBinding(l.vm)) {
		return ErrAuthority
	}
	st, err := os.Lstat(l.Dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return ErrAuthority
	}
	base := filepath.Join(l.Dir, id)
	var lock *os.File
	if l.vm != "" && (!l.enroll || l.returning != nil) {
		lock, err = os.OpenFile(base+".lock", os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	} else {
		lock, err = openLedgerLock(base)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if !privateFile(lock) {
		return ErrAuthority
	}
	flags := syscall.LOCK_EX
	if l.try {
		flags |= syscall.LOCK_NB
	}
	if l.exitWait != nil {
		if !l.try || l.vm == "" || lockForExit(l.exitWait, lock) != nil {
			return ErrAuthority
		}
	} else if err := syscall.Flock(int(lock.Fd()), flags); err != nil {
		return err
	}
	floor, err := readPosition(lock)
	if err != nil {
		return err
	}
	a, err := l.readRecord(id)
	if errors.Is(err, os.ErrNotExist) {
		a = authority{Version: 1, Node: l.Node, Workload: id}
	} else if err != nil {
		return err
	}
	if !a.position().matchesFloor(floor) || !l.matchesBinding(a) || a.VMRevision == math.MaxUint64 {
		return ErrAuthority
	}
	before := a
	if err := fn(&a); err != nil {
		return err
	}
	if before != a {
		a.Version = a.Transfer.recordVersion()
		if l.vm != "" {
			a.VMBinding = l.vm
			a.VMRevision = before.VMRevision + 1
			a.Version = a.vmRecordVersion()
		}
		if !a.validFor(l.Node, id) || !before.position().precedes(a.position()) {
			return ErrAuthority
		}
		tmp, err := os.CreateTemp(l.Dir, ".authority-")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		err = json.NewEncoder(tmp).Encode(a)
		if err == nil {
			err = tmp.Sync()
		}
		closeErr := tmp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err := os.Rename(tmp.Name(), base+".json"); err != nil {
			return err
		}
	}
	// Even an idempotent retry must establish durability if the previous
	// rename succeeded but its parent-directory sync failed.
	dir, err := os.Open(l.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return err
	}
	return floor.advance(lock, a.position())
}

// Adopt creates the first epoch only for a newly identified workload. The
// caller must verify unique identity and never use adoption for recovery.
func (l Ledger) Adopt(id string) error {
	return writer{Ledger: l}.adopt(id)
}

func (l writer) adopt(id string) error {
	l.enroll = true
	return l.edit(id, func(a *authority) error {
		if a.Epoch != 0 {
			return ErrAuthority
		}
		a.Epoch = 1
		a.Phase = "owner"
		return nil
	})
}

func (l Ledger) Fence(g Grant, r Runtime) error {
	return writer{Ledger: l}.fence(g, r)
}

func (l writer) fence(g Grant, r Runtime) error {
	g = g.intent() // the immutable archive is produced only after a successful fence
	if !g.validMove() || g.Source != l.Node || g.VM != (l.vm != "") {
		return ErrAuthority
	}
	// Persist the start denial before calling the external helper. A crash
	// during quarantine leaves "fencing"; retry must inspect actual state.
	if err := l.edit(g.Workload, func(a *authority) error {
		if a.Transfer == g && (a.Phase == "fencing" || a.Phase == "fenced") {
			return nil
		}
		if a.Phase != "owner" || a.VMRun != "" || a.Epoch == math.MaxUint64 || g.Epoch != a.Epoch+1 ||
			!a.permitsStorage(g) {
			return ErrAuthority
		}
		a.Transfer = g
		a.Origin = liveReceipt{}
		a.Phase = "fencing"
		return nil
	}); err != nil {
		return err
	}
	// Serialize the side effect with grants and other attempts.
	return l.edit(g.Workload, func(a *authority) error {
		if a.Transfer != g {
			return ErrAuthority
		}
		if a.Phase == "fenced" {
			return nil
		}
		if a.Phase != "fencing" {
			return ErrAuthority
		}
		if err := r.Quarantine(g); err != nil {
			return err
		}
		a.Phase = "fenced"
		return nil
	})
}

func (l Ledger) Prepare(g Grant, r Runtime) error {
	return writer{Ledger: l}.prepare(g, r)
}

func (l writer) prepare(g Grant, r Runtime) error {
	if !g.valid() || g.Destination != l.Node || g.VM != (l.vm != "") {
		return ErrAuthority
	}
	l.enroll = true
	return l.edit(g.Workload, func(a *authority) error {
		if a.Transfer == g && a.Phase == "prepared" {
			if a.VMReturn != l.returning.digest() {
				return ErrAuthority
			}
			return nil
		}
		if a.Epoch != 0 && (a.Phase != "relinquished" || g.Epoch <= a.Epoch || !g.PreservesProtection(a.Transfer)) {
			return ErrAuthority
		}
		if g.VM && a.Epoch != 0 && (l.returning == nil || !a.ActivationConfirmed) {
			return ErrAuthority
		}
		if err := r.Prepare(g); err != nil {
			return err
		}
		a.Transfer = g
		a.Epoch = g.Epoch
		a.ActivationConfirmed = false
		a.RetainedRemoved = false
		a.VMReturn = l.returning.digest()
		a.Phase = "prepared"
		return nil
	})
}

// Relinquish returns the only grant this source can send, strictly after the
// local record has been synced. A lost response can retransmit the same grant.
func (l Ledger) Relinquish(preparedBy string, g Grant) (Grant, error) {
	return writer{Ledger: l}.relinquish(preparedBy, g, nil)
}

func (l writer) relinquish(preparedBy string, g Grant, verify func() error) (Grant, error) {
	if !g.valid() || g.Source != l.Node || g.Destination != preparedBy || g.VM != (l.vm != "") || g.VM != (verify != nil) {
		return Grant{}, ErrAuthority
	}
	err := l.edit(g.Workload, func(a *authority) error {
		if a.Phase == "relinquished" && a.Transfer == g {
			return nil
		}
		if a.Transfer != g.intent() || a.Phase != "fenced" {
			return ErrAuthority
		}
		if verify != nil {
			if err := verify(); err != nil {
				return err
			}
		}
		a.Epoch = g.Epoch
		a.Transfer = g
		a.Phase = "relinquished"
		return nil
	})
	if err != nil {
		return Grant{}, err
	}
	return g, nil
}

// ConfirmActivation records the destination's acknowledgement for this exact
// relinquished epoch. It never grants execution permission to the source.
func (l Ledger) ConfirmActivation(g Grant) error {
	return writer{Ledger: l}.confirmActivation(g)
}

func (l writer) confirmActivation(g Grant) error {
	if !g.valid() || g.Source != l.Node {
		return ErrAuthority
	}
	return l.edit(g.Workload, func(a *authority) error {
		if a.Phase != "relinquished" || a.Transfer != g || a.Epoch != g.Epoch {
			return ErrAuthority
		}
		a.ActivationConfirmed = true
		return nil
	})
}

// RemoveRetained holds the same workload lock as any new ownership epoch
// through removal and acknowledgement. An interrupted removal can be retried.
func (l Ledger) RemoveRetained(g Grant, remove func() error) error {
	if !g.valid() || g.Source != l.Node {
		return ErrAuthority
	}
	return l.edit(g.Workload, func(a *authority) error {
		if a.Phase != "relinquished" || a.Transfer != g || !a.ActivationConfirmed || a.Epoch != g.Epoch {
			return ErrAuthority
		}
		if a.RetainedRemoved {
			return nil
		}
		if err := remove(); err != nil {
			return err
		}
		a.RetainedRemoved = true
		return nil
	})
}

func TransferComplete(phase string) bool {
	return phase == "transferred" || phase == "cleaned"
}

func (l Ledger) Accept(authenticatedSource string, g Grant) error {
	return writer{Ledger: l}.accept(authenticatedSource, g, nil)
}

func (l writer) accept(authenticatedSource string, g Grant, verify func() error) error {
	if !g.valid() || authenticatedSource != g.Source || l.Node != g.Destination || g.VM != (l.vm != "") || g.VM != (verify != nil) {
		return ErrAuthority
	}
	return l.edit(g.Workload, func(a *authority) error {
		if a.Transfer != g || a.Epoch != g.Epoch || (a.Phase != "prepared" && a.Phase != "owner") {
			return ErrAuthority
		}
		if verify != nil {
			if a.VMRun != "" {
				return ErrAuthority
			}
			if err := verify(); err != nil {
				return err
			}
		}
		a.VMReturn = ""
		a.Phase = "owner"
		return nil
	})
}

// MayStart is the read-only check a pre-start hook must make. In the live
// adapter the helper must also serialize actual starts with quarantine.
// Missing state never initializes or guesses an epoch.
func (l Ledger) MayStart(id string) bool {
	if !validID(id) || !validID(l.Node) {
		return false
	}
	// Serialize the check with a writer's rename *and* directory fsync.
	lock, err := os.OpenFile(filepath.Join(l.Dir, id+".lock"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer lock.Close()
	if !privateFile(lock) || syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return false
	}
	d, err := os.OpenFile(l.Dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer d.Close()
	st, err := d.Stat()
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || d.Sync() != nil {
		return false
	}
	floor, err := readPosition(lock)
	if err != nil {
		return false
	}
	a, err := l.readRecord(id)
	return err == nil && a.VMBinding == "" && a.Phase == "owner" && a.position().matchesFloor(floor)
}

// Status returns the durable phase and the last transaction for reconciliation.
func (l Ledger) Status(id string) (string, uint64, Grant, error) {
	var phase string
	var epoch uint64
	var grant Grant
	err := l.edit(id, func(a *authority) error { phase, epoch, grant = a.observedPhase(), a.Epoch, a.Transfer; return nil })
	return phase, epoch, grant, err
}

// Observation reads the last atomic ledger record for display without taking
// the execution lock. Mutations always recheck under the lock.
func (l Ledger) Observation(id string) (string, Grant, error) {
	phase, _, g, err := l.inspect(id, false)
	if phase == "" && err == nil {
		phase = "registered"
	}
	return phase, g, err
}

// Inspect returns the planning snapshot of Status without creating a
// directory, lock or record. A busy writer makes the check inconclusive.
// Actual transitions always validate again under their exclusive lock.
func (l Ledger) Inspect(id string) (string, uint64, Grant, error) {
	return l.inspect(id, true)
}

func (l Ledger) inspect(id string, shared bool) (string, uint64, Grant, error) {
	if !validID(id) || !validID(l.Node) {
		return "", 0, Grant{}, ErrAuthority
	}
	st, e := os.Lstat(l.Dir)
	if errors.Is(e, os.ErrNotExist) {
		return "", 0, Grant{}, nil
	}
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", 0, Grant{}, ErrAuthority
	}
	// Read the position first. An active writer can advance the record
	// between these reads without making a valid observation look stale.
	lock, e := os.OpenFile(filepath.Join(l.Dir, id+".lock"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	var floor position
	if e == nil {
		defer lock.Close()
		if shared && syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
			return "", 0, Grant{}, ErrAuthority
		}
		floor, e = readPosition(lock)
		if e != nil {
			return "", 0, Grant{}, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", 0, Grant{}, e
	}
	a, e := l.readRecord(id)
	if errors.Is(e, os.ErrNotExist) {
		if floor.epoch != 0 {
			return "", 0, Grant{}, ErrAuthority
		}
		return "", 0, Grant{}, nil
	}
	if e != nil {
		return "", 0, Grant{}, e
	}
	if lock == nil || !a.position().matchesFloor(floor) {
		return "", 0, Grant{}, ErrAuthority
	}
	return a.observedPhase(), a.Epoch, a.Transfer, nil
}
