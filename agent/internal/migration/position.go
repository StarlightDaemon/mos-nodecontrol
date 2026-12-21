package migration

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// The existing lock is independent of atomic replacement of the JSON
// record. Keep the latest durable epoch and step in it. Restoring or
// losing just the JSON file must never bring back a former owner.
// Neither file alone can establish ownership. Reverting a whole machine
// (both files together) still needs external isolation and reconciliation.
type position struct {
	epoch uint64
	step  uint8
}

func (a authority) position() position {
	var step uint8
	switch a.observedPhase() {
	case "prepared":
		step = 1
	case "owner":
		step = 2
	case "fencing":
		step = 3
	case "fenced":
		step = 4
	case "relinquished":
		step = 5
	case "transferred":
		step = 6
	case "cleaned":
		step = 7
	}
	return position{a.Epoch, step}
}

func (p position) precedes(other position) bool {
	return p.epoch < other.epoch || (p.epoch == other.epoch && p.step < other.step)
}

// Fixed width. Never truncate or replace the lock inode. An empty lock
// belongs to a legacy installation or to a newly registered workload.
func (p position) text() string {
	return fmt.Sprintf("NC1 %020d %d\n", p.epoch, p.step)
}

func readPosition(lock *os.File) (position, error) {
	if !privateFile(lock) {
		return position{}, ErrAuthority
	}
	var data [64]byte
	n, err := lock.ReadAt(data[:], 0)
	if err != io.EOF {
		return position{}, ErrAuthority
	}
	if n == 0 {
		return position{}, nil
	}
	var p position
	raw := string(data[:n])
	if _, err := fmt.Sscanf(raw, "NC1 %d %d", &p.epoch, &p.step); err != nil || p.epoch == 0 || p.step < 1 || p.step > 7 || p.text() != raw {
		return position{}, ErrAuthority
	}
	return p, nil
}

// If the JSON was synced but the process exited before updating the lock,
// the next exclusive edit completes the update. A position ahead of the
// JSON, or a damaged position, is never silently reset.
func (p position) advance(lock *os.File, next position) error {
	if next.precedes(p) {
		return ErrAuthority
	}
	if p != next {
		if _, err := lock.WriteAt([]byte(next.text()), 0); err != nil {
			return err
		}
	}
	if next.epoch == 0 {
		return nil
	}
	return lock.Sync()
}

func openLedgerLock(base string) (*os.File, error) {
	const flags = os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	lock, err := os.OpenFile(base+".lock", flags, 0)
	if !errors.Is(err, os.ErrNotExist) {
		return lock, err
	}
	// A committed ownership record must already have a lock. Creating an
	// empty replacement would discard the second check on old records.
	if _, e := os.Lstat(base + ".json"); !errors.Is(e, os.ErrNotExist) {
		return nil, ErrAuthority
	}
	lock, err = os.OpenFile(base+".lock", flags|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return os.OpenFile(base+".lock", flags, 0)
	}
	return lock, err
}
