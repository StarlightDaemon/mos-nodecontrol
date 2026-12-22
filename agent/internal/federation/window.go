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

// PairingWindowID identifies the current timed permission. A closed,
// absent or invalid permit has no identifier.
func PairingWindowID(dir string) int64 {
	if end, open := pairingWindow(dir, time.Now()); open {
		return end.UnixNano()
	}
	return 0
}

func (p *Pairing) window() int64 { return PairingWindowID(p.o.dir) }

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

// FinishEnrollment may only close the exact window in which a direct peer
// was added. A late notification cannot close another administrator's
// window. This route has no way to open, prolong or otherwise change it.
func (f FileRegistry) FinishEnrollment(window int64, pin string) (bool, error) {
	closed := false
	err := withRegistryLock(f.Dir, func() error {
		now := time.Now()
		end, open := pairingWindow(f.Dir, now)
		if !open || end.UnixNano() != window {
			return nil
		}
		peers, err := Peers(f.Dir)
		if err != nil {
			return err
		}
		peer, ok := peers[pin]
		if !ok || peer.IntroducedBy != "" || peer.Added < end.Add(-enrollmentWindow).Unix() || peer.Added > now.Unix() {
			return nil
		}
		if err := writePairingLock(f.Dir, true, now); err != nil {
			return err
		}
		closed = true
		return nil
	})
	return closed, err
}

// Hold the window while a batch is being sent. A fast response must never
// end enrollment before the rest of the explicitly selected requests start.
func (p *Pairing) startRequests() func() {
	p.mu.Lock()
	p.starting++
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.starting--
		p.closeWhenFinished()
	}
}

// closeWhenFinished runs with p.mu held. Only completion of a direct
// exchange counts. Administrators who enabled introductions keep their
// original deadline so that the other links can finish too.
func (p *Pairing) closeWhenFinished() {
	window, pin := p.completedWindow, p.completedPeer
	if window == 0 || p.AcceptIntroductions || p.starting != 0 {
		return
	}
	if !p.inWindow(window) {
		p.completedWindow, p.completedPeer = 0, ""
		return
	}
	for _, req := range p.out {
		if req.Window == window {
			return
		}
	}
	for _, req := range p.in {
		if req.Window == window {
			return
		}
	}
	closed, err := p.o.registry().FinishEnrollment(window, pin)
	if err != nil {
		p.Log("cannot finish enrollment", "err", err)
		p.event("warning", "The link was added, but pairing could not close early. Choose Lock pairing now.")
		return
	}
	p.completedWindow, p.completedPeer = 0, ""
	if closed {
		p.event("locked", "Pairing closed after the last link was confirmed. To add a server, unlock pairing on both ends.")
	}
}
