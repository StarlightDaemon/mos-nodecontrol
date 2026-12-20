// Package logging writes the agent's log file.
//
// The agent never writes to stdout or stderr: under MOS those are redirected
// away from the boot script's pipe. Logs go to a mounted pool when one is
// configured, and otherwise to the RAM-backed /var/log with a warning, so
// nothing bulky lands on the boot disk.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// DefaultMaxBytes is the size at which the log file is rotated once.
const DefaultMaxBytes = 1 << 20

// File is a size-capped, reopenable log file. It keeps one previous
// generation (path + ".1"). Reopen supports external rotation: after a tool
// renames the file, a SIGHUP makes the agent start a fresh one.
type File struct {
	mu      sync.Mutex
	path    string
	max     int64
	f       *os.File
	size    int64
	rotated bool // rename succeeded but the replacement could not yet be opened
}

// Open opens (creating directories as needed) the log file at path.
func Open(path string, maxBytes int64) (*File, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	l := &File{path: path, max: maxBytes}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *File) open() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if l.f != nil {
		l.f.Close()
	}
	l.f, l.size, l.rotated = f, st.Size(), false
	return nil
}

// Path returns the file's path.
func (l *File) Path() string { return l.path }

// Write implements io.Writer.
func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return 0, os.ErrClosed
	}
	if l.rotated {
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	if l.size+int64(len(p)) > l.max && l.size > 0 {
		if err := l.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *File) rotate() error {
	if err := os.Rename(l.path, l.path+".1"); err != nil && !os.IsNotExist(err) {
		return err
	}
	l.rotated = true
	return l.open()
}

// Reopen replaces the current file only after the new one opens successfully.
func (l *File) Reopen() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open()
}

// Close closes the file.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// NewLogger returns a text logger writing to w.
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// ChoosePath decides where the log file goes. When a log pool is configured
// and really mounted, logs go to <pool>/.mos-nodecontrol/logs; otherwise to
// the fallback directory and warning explains why.
func ChoosePath(cfg *config.Config) (path string, warning string) {
	fallback := filepath.Join(cfg.FallbackLogDir, config.LogFileName)
	pool := cfg.PoolMountPath()
	if pool == "" {
		return fallback, "no log pool configured; logging to " + cfg.FallbackLogDir + " (RAM-backed, lost at reboot)"
	}
	mounted, err := mos.IsMountPoint(cfg.MountInfoPath, pool)
	if err != nil {
		return fallback, fmt.Sprintf("cannot check whether pool %q is mounted (%v); logging to %s", cfg.LogPool, err, cfg.FallbackLogDir)
	}
	if !mounted {
		return fallback, fmt.Sprintf("pool %q is not mounted; logging to %s (RAM-backed, lost at reboot)", cfg.LogPool, cfg.FallbackLogDir)
	}
	return filepath.Join(pool, config.PoolLogSubdir, config.LogFileName), ""
}
