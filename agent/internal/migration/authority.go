package migration

import (
	"encoding/hex"
	"encoding/json"
	"errors"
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
	Transaction string `json:"transaction"`
	Workload    string `json:"workload"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Epoch       uint64 `json:"epoch"`
	Digest      string `json:"sha256"`
}

func (g Grant) validMove() bool {
	return validID(g.Transaction) && validID(g.Workload) && validID(g.Source) && validID(g.Destination) && g.Source != g.Destination && g.Epoch > 1
}
func (g Grant) valid() bool {
	d, err := hex.DecodeString(g.Digest)
	return g.validMove() && err == nil && len(d) == 32
}
func (g Grant) intent() Grant { g.Digest = ""; return g }

type authority struct {
	Version             int    `json:"version"`
	Node                string `json:"node"`
	Workload            string `json:"workload"`
	Epoch               uint64 `json:"epoch"`
	Phase               string `json:"phase"`
	Transfer            Grant  `json:"transfer"`
	ActivationConfirmed bool   `json:"activation_confirmed,omitempty"`
	RetainedRemoved     bool   `json:"retained_removed,omitempty"`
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
	if !validID(id) || !validID(l.Node) {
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
	lock, err := os.OpenFile(base+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var a authority
	b, err := os.ReadFile(base + ".json")
	switch {
	case err == nil:
		if json.Unmarshal(b, &a) != nil || a.Version != 1 || a.Node != l.Node || a.Workload != id || a.Epoch == 0 {
			return ErrAuthority
		}
	case errors.Is(err, os.ErrNotExist):
		a = authority{Version: 1, Node: l.Node, Workload: id}
	default:
		return err
	}
	before := a
	if err := fn(&a); err != nil {
		return err
	}
	if before != a {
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
	return dir.Sync()
}

// Adopt creates the first epoch only for a newly identified workload. The
// caller must verify unique identity and never use adoption for recovery.
func (l Ledger) Adopt(id string) error {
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
	g = g.intent() // the immutable archive is produced only after a successful fence
	if !g.validMove() || g.Source != l.Node {
		return ErrAuthority
	}
	// Persist the start denial before calling the external helper. A crash
	// during quarantine leaves "fencing"; retry must inspect actual state.
	if err := l.edit(g.Workload, func(a *authority) error {
		if a.Transfer == g && (a.Phase == "fencing" || a.Phase == "fenced") {
			return nil
		}
		if a.Phase != "owner" || a.Epoch == math.MaxUint64 || g.Epoch != a.Epoch+1 {
			return ErrAuthority
		}
		a.Transfer = g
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
	if !g.valid() || g.Destination != l.Node {
		return ErrAuthority
	}
	return l.edit(g.Workload, func(a *authority) error {
		if a.Transfer == g && a.Phase == "prepared" {
			return nil
		}
		if a.Epoch != 0 && (a.Phase != "relinquished" || g.Epoch <= a.Epoch) {
			return ErrAuthority
		}
		if err := r.Prepare(g); err != nil {
			return err
		}
		a.Transfer = g
		a.Epoch = g.Epoch
		a.ActivationConfirmed = false
		a.RetainedRemoved = false
		a.Phase = "prepared"
		return nil
	})
}

// Relinquish returns the only grant this source can send, strictly after the
// local record has been synced. A lost response can retransmit the same grant.
func (l Ledger) Relinquish(preparedBy string, g Grant) (Grant, error) {
	if !g.valid() || g.Source != l.Node || g.Destination != preparedBy {
		return Grant{}, ErrAuthority
	}
	err := l.edit(g.Workload, func(a *authority) error {
		if a.Phase == "relinquished" && a.Transfer == g {
			return nil
		}
		if a.Transfer != g.intent() || a.Phase != "fenced" {
			return ErrAuthority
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
	if !g.valid() || authenticatedSource != g.Source || l.Node != g.Destination {
		return ErrAuthority
	}
	return l.edit(g.Workload, func(a *authority) error {
		if a.Transfer != g || a.Epoch != g.Epoch || (a.Phase != "prepared" && a.Phase != "owner") {
			return ErrAuthority
		}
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
	lock, err := os.OpenFile(filepath.Join(l.Dir, id+".lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return false
	}
	d, err := os.Open(l.Dir)
	if err != nil {
		return false
	}
	defer d.Close()
	st, err := d.Stat()
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || d.Sync() != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(l.Dir, id+".json"))
	if err != nil {
		return false
	}
	var a authority
	if json.Unmarshal(b, &a) != nil || a.Version != 1 || a.Workload != id || a.Node != l.Node || a.Phase != "owner" {
		return false
	}
	return (a.Epoch == 1 && a.Transfer == (Grant{})) || (a.Transfer.valid() && a.Transfer.Destination == l.Node && a.Transfer.Workload == id && a.Epoch == a.Transfer.Epoch)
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
	if !validID(id) || !validID(l.Node) {
		return "", Grant{}, ErrAuthority
	}
	raw, e := os.ReadFile(filepath.Join(l.Dir, id+".json"))
	if errors.Is(e, os.ErrNotExist) {
		return "registered", Grant{}, nil
	}
	if e != nil {
		return "", Grant{}, e
	}
	var a authority
	if json.Unmarshal(raw, &a) != nil || a.Version != 1 || a.Node != l.Node || a.Workload != id || a.Epoch == 0 {
		return "", Grant{}, ErrAuthority
	}
	return a.observedPhase(), a.Transfer, nil
}
