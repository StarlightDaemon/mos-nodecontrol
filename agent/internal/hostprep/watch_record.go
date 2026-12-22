package hostprep

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
)

// The native provider keeps a protected, durable copy of the original
// configuration and a description of the exact proposed result. This
// record contains only bindings. Never store credentials or a copy of
// MOS networking settings in the task database or the watch directory.
type BridgeSnapshot struct {
	Boot, Before, After string
}

func (s BridgeSnapshot) valid() bool {
	return canonicalID(s.Boot) && validDigest(s.Before) && validDigest(s.After) && s.Before != s.After
}

type watchRecord struct {
	Version  int
	Binding  string
	Snapshot BridgeSnapshot
	Expires  int64
}

// Distinguish a damaged record or a copied arm marker from a decision.
// Access control comes from the service-owned directory.
func (a watchRecord) encode(name string) []byte {
	s, _ := json.Marshal(a)
	d := sha256.Sum256(append([]byte(name+"\n"), s...))
	return append(append(s, '\n'), hex.EncodeToString(d[:])...)
}

// A reboot or a new worker never extends a confirmation window. On
// restart only rollback and inspection of the old change are possible.
func watchBinding(r Receipt) string {
	if !r.Valid() || !r.Operation.IsBridge() {
		return ""
	}
	switch r.State {
	case Applying, Confirming, Inspect:
	default:
		return ""
	}
	r.State = Applying
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

type watchFiles struct {
	path string
	dir  *os.File
}

func openWatch(path string) (*watchFiles, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrJournal
	}
	dir, err := privatefile.Pin(path, true)
	if err != nil {
		return nil, ErrJournal
	}
	w := &watchFiles{path, dir}
	if unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil || !w.current() {
		dir.Close()
		return nil, ErrJournal
	}
	return w, nil
}

func (w *watchFiles) current() bool {
	again, err := privatefile.Pin(w.path, true)
	if err != nil {
		return false
	}
	defer again.Close()
	now, err := again.Stat()
	old, e := w.dir.Stat()
	return err == nil && e == nil && os.SameFile(old, now)
}

const (
	watchArmed  = "armed"
	watchKept   = "confirmed"
	watchUndone = "restored"
)

func (w *watchFiles) read(name string) (watchRecord, bool, error) {
	if !w.current() {
		return watchRecord{}, false, ErrJournal
	}
	st, err := privatefile.Inspect(w.dir, name, false)
	if err == nil && st == nil {
		return watchRecord{}, false, nil
	}
	if err != nil || st.Size() < 1 || st.Size() > 1024 {
		return watchRecord{}, false, ErrJournal
	}
	f, err := privatefile.OpenTransfer(w.dir, name, false)
	if err != nil {
		return watchRecord{}, false, ErrJournal
	}
	defer f.Close()
	var a watchRecord
	b, err := io.ReadAll(io.LimitReader(f, 1025))
	payload, _, split := bytes.Cut(b, []byte{'\n'})
	now, e := privatefile.CheckTransfer(w.dir, name, f)
	if err != nil || e != nil || !os.SameFile(st, now) || int64(len(b)) != st.Size() || !split ||
		json.Unmarshal(payload, &a) != nil || a.Version != 1 || !validDigest(a.Binding) ||
		!a.Snapshot.valid() || a.Expires <= 0 {
		return watchRecord{}, false, ErrJournal
	}
	if !bytes.Equal(b, a.encode(name)) || !w.current() {
		return watchRecord{}, false, ErrJournal
	}
	return a, true, nil
}

// The provider supplies a fresh, private, durable directory per operation.
// Refuse to replace anything, including evidence of a partial write.
func (w *watchFiles) write(name string, a watchRecord) error {
	b := a.encode(name)
	if !w.current() {
		return ErrJournal
	}
	f, err := privatefile.Append(w.dir, name, nil)
	if err != nil {
		return ErrJournal
	}
	n, err := f.Write(b)
	syncErr := f.Sync()
	_, checkErr := privatefile.CheckTransfer(w.dir, name, f)
	if f.Close() != nil || err != nil || n != len(b) || syncErr != nil || checkErr != nil || w.dir.Sync() != nil {
		return ErrJournal
	}
	actual, ok, err := w.read(name)
	if err != nil || !ok || actual != a {
		return ErrJournal
	}
	return nil
}

func (w *watchFiles) state() (watchRecord, string, error) {
	var a watchRecord
	var state string
	for _, name := range []string{watchArmed, watchKept, watchUndone} {
		record, found, err := w.read(name)
		if err != nil {
			return watchRecord{}, "", ErrJournal
		}
		if !found {
			continue
		}
		if name == watchArmed {
			a = record
		} else if state != watchArmed || a != record {
			return watchRecord{}, "", ErrJournal
		}
		state = name
	}
	return a, state, nil
}

func bootTime() (int64, error) {
	var t unix.Timespec
	if unix.ClockGettime(unix.CLOCK_BOOTTIME, &t) != nil || t.Nano() < 0 {
		return 0, ErrUncertain
	}
	return t.Nano(), nil
}

// Use a one-shot absolute boot clock timer. Wall clock changes cannot
// extend the review. Time spent suspended counts against the window.
func deadlineTimer(span time.Duration) (*os.File, int64, error) {
	now, err := bootTime()
	deadline := now + int64(span)
	if err != nil || span <= 0 || deadline <= now || span > 5*time.Minute {
		return nil, 0, ErrUncertain
	}
	fd, err := unix.TimerfdCreate(unix.CLOCK_BOOTTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return nil, 0, ErrUncertain
	}
	timer := os.NewFile(uintptr(fd), "network rollback")
	if unix.TimerfdSettime(fd, unix.TFD_TIMER_ABSTIME, &unix.ItimerSpec{Value: unix.NsecToTimespec(deadline)}, nil) != nil {
		timer.Close()
		return nil, 0, ErrUncertain
	}
	return timer, deadline, nil
}
