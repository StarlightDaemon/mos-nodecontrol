package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	epoch    uint64
	step     uint8
	revision uint64 // VM start and stop also advance within one ownership epoch.
	digest   [sha256.Size]byte
}

func (a authority) position() position {
	var step uint8
	switch a.observedPhase() {
	case "prepared", liveIncoming, liveReceiving, liveCancelled, livePaused, liveAccepted, liveResuming:
		step = 1
	case "owner", liveSending:
		step = 2
	case "fencing":
		step = 3
	case "fenced":
		step = 4
	case "relinquished", liveSent:
		step = 5
	case "transferred":
		step = 6
	case "cleaned":
		step = 7
	}
	p := position{epoch: a.Epoch, step: step, revision: a.VMRevision}
	if p.revision != 0 {
		// Hash only the fixed authority schema. No paths, guest XML or keys.
		raw, _ := json.Marshal(a)
		p.digest = sha256.Sum256(raw)
	}
	return p
}

func (p position) precedes(other position) bool {
	if p.epoch != other.epoch {
		return p.epoch < other.epoch
	}
	if p.step != other.step {
		return p.step < other.step
	}
	return p.revision < other.revision
}

// A VM never had a legacy lock. Missing, truncated and downgraded locks
// must not resurrect an earlier idle record while a launch is outstanding.
func (p position) matchesFloor(floor position) bool {
	if p.revision != 0 || floor.revision != 0 {
		// A changed or partially persisted VM record needs reconciliation.
		// In particular, never interpret a lost run field as proof of a stop.
		return p == floor
	}
	return !p.precedes(floor)
}

// Fixed width. Never truncate or replace the lock inode. An empty lock
// belongs to a legacy installation or to a newly registered workload.
func (p position) text() string {
	if p.revision != 0 {
		return fmt.Sprintf("NC2 %020d %d %020d %x\n", p.epoch, p.step, p.revision, p.digest)
	}
	return fmt.Sprintf("NC1 %020d %d\n", p.epoch, p.step)
}

func readPosition(lock *os.File) (position, error) {
	if !privateFile(lock) {
		return position{}, ErrAuthority
	}
	var data [128]byte
	n, err := lock.ReadAt(data[:], 0)
	if err != io.EOF {
		return position{}, ErrAuthority
	}
	if n == 0 {
		return position{}, nil
	}
	var p position
	raw := string(data[:n])
	if n == len((position{revision: 1}).text()) {
		var digest string
		if _, err = fmt.Sscanf(raw, "NC2 %d %d %d %s", &p.epoch, &p.step, &p.revision, &digest); err != nil || len(digest) != hex.EncodedLen(len(p.digest)) {
			return position{}, ErrAuthority
		}
		_, err = hex.Decode(p.digest[:], []byte(digest))
	} else {
		_, err = fmt.Sscanf(raw, "NC1 %d %d", &p.epoch, &p.step)
	}
	if err != nil || p.epoch == 0 || p.step < 1 || p.step > 7 || p.text() != raw {
		return position{}, ErrAuthority
	}
	return p, nil
}

// A container edit can finish an interrupted position update. A VM edit
// must have begun from two matching records. Only this write can advance
// its revision. No reader repairs a disagreement.
func (p position) advance(lock *os.File, next position) error {
	if next.precedes(p) || next.revision < p.revision {
		return ErrAuthority
	}
	if p != next {
		if next.revision != 0 && (next.revision != p.revision+1 || p.epoch != 0 && p.revision == 0) {
			return ErrAuthority
		}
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
