package federation

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A lock without a current permit is closed. Older versions see the marker
// as locked too. The permit survives a worker restart only. No
// request, successful pairing or browser refresh moves the deadline.
const (
	enrollmentWindow = 10 * time.Minute
	permitPrefix     = "open-v1:"
)

// pairingWindow returns the deadline and whether the window is open. A
// nonzero deadline with open=false lets the agent clean up expired requests.
// Missing, empty, damaged, symlinked and non-regular files all fail closed.
func pairingWindow(dir string, now time.Time) (time.Time, bool) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > 48 {
		return time.Time{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, 49))
	if err != nil || len(data) > 48 {
		return time.Time{}, false
	}
	stamp, ok := strings.CutPrefix(string(data), permitPrefix)
	if !ok {
		return time.Time{}, false
	}
	unix, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || unix <= 0 || strconv.FormatInt(unix, 10) != stamp {
		return time.Time{}, false
	}
	start := time.Unix(0, unix)
	end := start.Add(enrollmentWindow)
	return end, !now.Before(start) && now.Before(end)
}

func PairingLocked(dir string) bool {
	_, open := pairingWindow(dir, time.Now())
	return !open
}

// SetPairingLock atomically replaces the marker while holding the same lock
// as registry additions. Repeated opens never extend an active window.
func SetPairingLock(dir string, locked bool) error {
	return withRegistryLock(dir, func() error {
		now := time.Now()
		if !locked && !PairingLocked(dir) {
			return nil
		}
		return writePairingLock(dir, locked, now)
	})
}

func writePairingLock(dir string, locked bool, now time.Time) error {
	f, err := os.CreateTemp(dir, ".pairing-lock-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if !locked {
		_, err = f.WriteString(permitPrefix + strconv.FormatInt(now.UnixNano(), 10))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, lockFile)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// boundExpiry keeps a request from crossing into a subsequent window. Use
// the protocol clock for its lifetime and real elapsed time for the permit.
func (p *Pairing) boundExpiry(expires int64, window int64) (int64, error) {
	now := time.Now()
	end, open := pairingWindow(p.o.dir, now)
	if !open || end.UnixNano() != window {
		return 0, errLocked
	}
	limit := p.Now().Add(end.Sub(now)).Unix()
	return min(expires, limit), nil
}

func (p *Pairing) window() int64 {
	if end, open := pairingWindow(p.o.dir, time.Now()); open {
		return end.UnixNano()
	}
	return 0
}

func (p *Pairing) inWindow(window int64) bool {
	return window != 0 && window == p.window()
}

// ClosePairingOnStartup runs before the main process starts networking. A
// previous permit cannot reopen discovery after an upgrade or restoration.
// Do not rewrite an absent or already closed marker on every boot.
func ClosePairingOnStartup(dir string) error {
	st, err := os.Lstat(filepath.Join(dir, lockFile))
	if errors.Is(err, os.ErrNotExist) || (err == nil && st.Mode().IsRegular() && st.Size() == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	return SetPairingLock(dir, true)
}
