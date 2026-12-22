package vmguard

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"golang.org/x/sys/unix"
)

// A decision file stores two hashes. Neither can supply a missing task,
// identify a path to open, or reconstruct an administrator's credentials.
// An all-zero decision in a valid record withdraws the previous approval.
// Keep the withdrawal so an earlier pending review cannot mistake it for
// the absence of a decision.
type decision struct {
	value, revision [32]byte
}

type decisionStore struct {
	dir, name string
	sys       localSystem
	root      object
}

func (decisionStore) String() string     { return "[local VM decision store]" }
func (s decisionStore) GoString() string { return s.String() }

func decisionRevision(root, file object, value [32]byte) [32]byte {
	raw, _ := json.Marshal(struct {
		Protocol   string
		Root, File object
		Value      [32]byte
	}{"nodecontrol/vm-decision/1", root, file, value})
	return sha256.Sum256(raw)
}

func (s decisionStore) open() (*os.File, object, error) {
	dir, err := privatefile.Pin(s.dir, true)
	if err != nil {
		return nil, object{}, ErrTransfer
	}
	id, err := identify(int(dir.Fd()), true, 0)
	if err != nil || !privateObject(dir, id, s.sys, 0700) || s.root != (object{}) && id != s.root {
		dir.Close()
		return nil, object{}, ErrTransfer
	}
	return dir, id, nil
}

func (s decisionStore) read(dir *os.File) (decision, error) {
	fd := int(dir.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(fd, s.name, &st, unix.AT_SYMLINK_NOFOLLOW); err == unix.ENOENT {
		return decision{}, nil
	} else if err != nil {
		return decision{}, ErrTransfer
	}
	f, id, err := heldChild(fd, s.name, false, 2*sha256.Size)
	if err != nil {
		return decision{}, ErrTransfer
	}
	defer f.Close()
	if id.Mount != s.root.Mount || !privateObject(f, id, s.sys, 0600) {
		return decision{}, ErrTransfer
	}
	var result decision
	if _, err = io.ReadFull(f, result.value[:]); err != nil {
		return decision{}, ErrTransfer
	}
	if _, err = io.ReadFull(f, result.revision[:]); err != nil || result.revision != decisionRevision(s.root, id, result.value) {
		return decision{}, ErrTransfer
	}
	return result, nil
}

func (s decisionStore) current() (decision, error) {
	dir, _, err := s.open()
	if err != nil {
		return decision{}, ErrTransfer
	}
	defer dir.Close()
	return s.read(dir)
}

// Replace exactly the generation observed when the administrator reviewed
// the move. Serialize only this short update. No ledger lock or network
// operation is taken while writing. A lost reply requires a fresh read.
func (s decisionStore) replace(old decision, value [32]byte) (decision, error) {
	dir, _, err := s.open()
	if err != nil {
		return decision{}, ErrTransfer
	}
	defer dir.Close()
	fd := int(dir.Fd())
	if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		return decision{}, ErrTransfer
	}
	observed, err := s.read(dir)
	if err != nil || observed != old {
		return decision{}, ErrTransfer
	}
	f, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", fd), ".vm-decision-")
	if err != nil {
		return decision{}, ErrTransfer
	}
	published := false
	defer func() {
		if !published {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	var payload [2 * sha256.Size]byte
	if f.Truncate(int64(len(payload))) != nil {
		return decision{}, ErrTransfer
	}
	id, err := identify(int(f.Fd()), false, uint64(len(payload)))
	if err != nil || id.Mount != s.root.Mount || !privateObject(f, id, s.sys, 0600) {
		return decision{}, ErrTransfer
	}
	next := decision{value, decisionRevision(s.root, id, value)}
	copy(payload[:], next.value[:])
	copy(payload[sha256.Size:], next.revision[:])
	n, err := f.Write(payload[:])
	if err != nil || n != len(payload) || f.Sync() != nil || f.Close() != nil {
		return decision{}, ErrTransfer
	}
	if unix.Renameat(fd, filepath.Base(f.Name()), fd, s.name) != nil {
		return decision{}, ErrTransfer
	}
	published = true
	if dir.Sync() != nil {
		return decision{}, ErrTransfer
	}
	if check, err := s.read(dir); err != nil || check != next {
		return decision{}, ErrTransfer
	}
	return next, nil
}
