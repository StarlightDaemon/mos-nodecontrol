package federation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
)

// The automatic pairing lock (OL-030, D-039). Off by default. When an
// administrator turns it on, this server locks pairing by itself a chosen
// number of minutes after the last server was added, or after pairing was
// last unlocked or the setting last changed, whichever is latest. It only
// ever turns the lock ON: nothing here unlocks.
//
// The setting lives in its own small file in the state directory. The root
// main process reads and writes it; the network process has no copy and no
// request that reaches it.
const AutoLockFile = "pairing-autolock.json"

// Bounds of the period, in minutes.
const (
	AutoLockMin = 5
	AutoLockMax = 7 * 24 * 60
)

// AutoLock is the saved setting.
type AutoLock struct {
	Version int `json:"version"`
	// Minutes is the period; 0 means off.
	Minutes int `json:"minutes"`
	// Since is when the period last started for a reason other than a
	// pairing: the setting was saved or pairing was unlocked (Unix seconds).
	Since int64 `json:"since,omitempty"`
	// LockedAt is when this server last locked pairing by itself, and
	// LockedAfter the period it used. Cleared when pairing is unlocked.
	LockedAt    int64 `json:"locked_at,omitempty"`
	LockedAfter int   `json:"locked_after,omitempty"`
}

var errAutoLockRange = errors.New("the automatic pairing lock takes a whole number of minutes from 5 to 10080 (7 days), or 0 for off")

// ReadAutoLock returns the saved setting. A missing file is "off".
func ReadAutoLock(dir string) (AutoLock, error) {
	raw, err := os.ReadFile(filepath.Join(dir, AutoLockFile))
	if errors.Is(err, os.ErrNotExist) {
		return AutoLock{Version: 1}, nil
	}
	if err != nil {
		return AutoLock{}, errors.New("the automatic pairing lock setting cannot be read")
	}
	var a AutoLock
	if len(raw) > 1024 || json.Unmarshal(raw, &a) != nil || a.Version != 1 || (a.Minutes != 0 && (a.Minutes < AutoLockMin || a.Minutes > AutoLockMax)) || a.Since < 0 || a.LockedAt < 0 {
		return AutoLock{}, errors.New("the automatic pairing lock setting is damaged; choose it again")
	}
	return a, nil
}

func writeAutoLock(dir string, a AutoLock) error {
	a.Version = 1
	raw, _ := json.Marshal(a)
	f, err := os.CreateTemp(dir, ".autolock-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(raw, '\n')); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, AutoLockFile))
	}
	return err
}

// SetAutoLock saves the period (0 turns it off) and starts it from now.
func SetAutoLock(dir string, minutes int, now time.Time) error {
	if minutes != 0 && (minutes < AutoLockMin || minutes > AutoLockMax) {
		return errAutoLockRange
	}
	// What an earlier automatic lock left is kept while the lock is on.
	old, _ := ReadAutoLock(dir)
	a := AutoLock{Minutes: minutes, LockedAt: old.LockedAt, LockedAfter: old.LockedAfter}
	if minutes != 0 {
		a.Since = now.Unix()
	}
	if err := writeAutoLock(dir, a); err != nil {
		return errors.New("the automatic pairing lock setting could not be saved: this server's storage is not writable")
	}
	return nil
}

// AutoLockUnlocked notes that pairing was unlocked: the period starts again
// and the note about the last automatic lock is cleared. It does nothing
// when there is nothing to change.
func AutoLockUnlocked(dir string, now time.Time) error {
	a, err := ReadAutoLock(dir)
	if err != nil {
		return err
	}
	if a.Minutes == 0 && a.LockedAt == 0 {
		return nil
	}
	a.LockedAt, a.LockedAfter = 0, 0
	if a.Minutes != 0 {
		a.Since = now.Unix()
	}
	return writeAutoLock(dir, a)
}

// autoLockAt is when the lock falls due: the period after the latest of the
// last added server and Since. ok is false while the setting is off.
//
// An "added" time later than now is left out. With the network process on
// its own, that time comes from the network process; one set far in the
// future would otherwise put the lock off for as long. Leaving it out can
// only make the lock come sooner.
func autoLockAt(a AutoLock, peers map[string]Peer, now time.Time) (at time.Time, ok bool) {
	if a.Minutes == 0 {
		return time.Time{}, false
	}
	from := a.Since
	for _, p := range peers {
		if p.Added > from && p.Added <= now.Unix() {
			from = p.Added
		}
	}
	return time.Unix(from, 0).Add(time.Duration(a.Minutes) * time.Minute), true
}

// AutoLockDue reports whether this server should lock pairing now: the
// setting is on, pairing is unlocked and the period is over. Any doubt (a
// setting or registry that cannot be read) is "not due": this function only
// ever asks for the lock to be turned on, and a damaged file must not act.
func AutoLockDue(dir string, now time.Time) (due bool, minutes int) {
	if end, open := pairingWindow(dir, time.Now()); !open {
		// Expiry is enforced by every request before this cleanup tick.
		if !end.IsZero() {
			return true, int(enrollmentWindow / time.Minute)
		}
		return false, 0
	}
	a, err := ReadAutoLock(dir)
	if err != nil {
		return false, 0
	}
	peers, err := Peers(dir)
	if err != nil {
		return false, 0
	}
	at, ok := autoLockAt(a, peers, now)
	return ok && !now.Before(at), a.Minutes
}

// AutoLockDone records that this server has just locked pairing by itself.
func AutoLockDone(dir string, minutes int, now time.Time) error {
	a, err := ReadAutoLock(dir)
	if err != nil {
		return err
	}
	a.LockedAt, a.LockedAfter = now.Unix(), minutes
	return writeAutoLock(dir, a)
}

// AutoLockStatus describes the setting for the status report, or nil when
// there is nothing to say (off, and no automatic lock in force).
func AutoLockStatus(dir string) *health.PairingAutoLock {
	a, err := ReadAutoLock(dir)
	if err != nil {
		return &health.PairingAutoLock{Problem: err.Error()}
	}
	locked := PairingLocked(dir)
	v := health.PairingAutoLock{Minutes: a.Minutes}
	if locked && a.LockedAt != 0 {
		v.LockedAt, v.LockedAfter = time.Unix(a.LockedAt, 0).UTC().Format(time.RFC3339), a.LockedAfter
	}
	if !locked {
		if peers, err := Peers(dir); err == nil {
			if at, ok := autoLockAt(a, peers, time.Now()); ok {
				v.At = at.UTC().Format(time.RFC3339)
			}
		}
	}
	if v.Minutes == 0 && v.LockedAt == "" {
		return nil
	}
	return &v
}
