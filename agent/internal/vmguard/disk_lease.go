package vmguard

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync"

	"golang.org/x/sys/unix"
)

// A Linux read lease catches writers that do not take our advisory lock.
// It covers only the open disk. It cannot exclude future launches, prove
// VM state or substitute for independent native writer exclusion.
type diskLease struct {
	mu     sync.RWMutex
	file   *os.File
	size   int64
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// Take ownership of f only on success. Subscribe before acquiring the
// lease. Every active reader checks its own descriptor on a process-wide
// notification. No notification by itself can authorize a read.
func leaseDisk(ctx context.Context, f *os.File, size int64) (*diskLease, error) {
	if f == nil || size < 1 || ctx.Err() != nil {
		return nil, ErrBusy
	}
	notice := make(chan os.Signal, 1)
	signal.Notify(notice, unix.SIGIO)
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK); err != nil {
		signal.Stop(notice)
		return nil, ErrBusy
	}
	inner, cancel := context.WithCancel(ctx)
	d := &diskLease{file: f, size: size, ctx: inner, cancel: cancel, done: make(chan struct{})}
	go d.watch(notice)
	return d, nil
}

// Do not hold up a conflicting open while the transport is waiting. Mark
// every reader unusable before giving up the lease. The caller still owns
// the file until the final state and stamp checks have finished.
func (d *diskLease) watch(notice chan os.Signal) {
	defer close(d.done)
	defer signal.Stop(notice)
	for d.current() {
		select {
		case <-notice:
		case <-d.ctx.Done():
		}
	}
	d.cancel()
	d.mu.Lock()
	_, _ = unix.FcntlInt(d.file.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
	d.mu.Unlock()
}

func (d *diskLease) close() {
	d.cancel()
	<-d.done
	d.file.Close()
}

// F_GETLEASE reports a pending break even before the signal is delivered.
// Check around every read as well as when publishing a result. A delayed
// notification or a forced kernel break must not expose changed bytes.
func (d *diskLease) current() bool {
	if d.ctx.Err() != nil {
		return false
	}
	state, err := unix.FcntlInt(d.file.Fd(), unix.F_GETLEASE, 0)
	return err == nil && state == unix.F_RDLCK && d.ctx.Err() == nil
}

func (d *diskLease) ReadAt(p []byte, off int64) (int, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if off < 0 || off > d.size || int64(len(p)) > d.size-off || !d.current() {
		return 0, ErrChanged
	}
	n, err := d.file.ReadAt(p, off)
	if !d.current() {
		clear(p[:n])
		return 0, ErrChanged
	}
	return n, err
}

func (d *diskLease) section() *io.SectionReader {
	return io.NewSectionReader(d, 0, d.size)
}
