package vmguard

import (
	"context"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

// NativeExclusion must verify the approved inactive definition and prevent
// every native launch and writer until fn returns. It must also ensure
// future starts pass the ownership guard. There is no native implementation
// yet. The storage code never invokes libvirt or starts a guest.
type NativeExclusion interface {
	WithStopped(context.Context, Approval, func() error) error
}

// As a destination runtime this can only prepare the exact expected disk.
// The source has a separate quarantine protocol.
type installer struct {
	ctx      context.Context
	slot     Slot
	staged   Staged
	dir      *os.File
	loc      location
	planned  Registration
	verified bool
	retained *diskLease
	prior    *Retained
}

func (i *installer) current() bool {
	return i.loc.current() && (i.retained == nil || i.retained.current())
}

func (i *installer) Quarantine(migration.Grant) error { return ErrTransfer }

// A lease covers the open file description, not the directory entry.
// Check the original name and marker both before recording the receipt
// and after the sync, immediately before installing by name.
func (i *installer) verifyIncoming() error {
	if !i.loc.incoming || !i.loc.marked || i.loc.id != i.staged.file || !i.current() {
		return ErrChanged
	}
	name := stageName(i.staged.offer.Grant)
	f, obj, err := heldChild(int(i.dir.Fd()), name, false, i.slot.a.Bytes)
	if err != nil {
		return ErrChanged
	}
	defer f.Close()
	if obj != i.staged.file {
		return ErrChanged
	}
	id, err := i.slot.inspectStage(f, i.staged.offer, false)
	if err != nil || id != obj || !i.current() {
		return ErrChanged
	}
	return nil
}

func (i *installer) place() error {
	s := i.slot
	if !i.current() || i.loc.incoming && i.verifyIncoming() != nil {
		return ErrChanged
	}
	if err := s.checkReceipt(i.dir, i.staged, i.loc.incoming); err != nil {
		return err
	}
	if !i.loc.incoming {
		return nil
	}
	if !s.vacant(i.dir) {
		return ErrOccupied
	}
	if i.verifyIncoming() != nil {
		return ErrChanged
	}
	parent := int(i.dir.Fd())
	tmp := stageName(i.staged.offer.Grant)
	target := filepath.Base(s.a.RelativeDisk)
	if err := unix.Renameat2(parent, tmp, parent, target, unix.RENAME_NOREPLACE); err != nil {
		if err == unix.EEXIST {
			return ErrOccupied
		}
		return ErrTransfer
	}
	i.loc.incoming = false
	return i.sync()
}

func (i *installer) sync() error {
	if !i.current() || i.loc.file.Sync() != nil || i.dir.Sync() != nil || !i.current() {
		return ErrTransfer
	}
	return nil
}

func (i *installer) verifyEntry() error {
	s := i.slot
	f, obj, err := heldChild(int(i.dir.Fd()), filepath.Base(s.a.RelativeDisk), false, s.a.Bytes)
	if err != nil {
		return ErrChanged
	}
	defer f.Close()
	expect := i.staged.file
	if i.loc.accessible {
		expect.Mode = 0660
	}
	if obj != expect || s.checkReceipt(i.dir, i.staged, false) != nil {
		return ErrChanged
	}
	var st unix.Stat_t
	if unix.Fstatat(int(i.dir.Fd()), stageName(i.staged.offer.Grant), &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT || !i.current() {
		return ErrChanged
	}
	return nil
}

// Once the name is durable, retire the staging marker before granting
// access. The independent receipt remains valid across a crash in between.
func (i *installer) unmark() error {
	if i.loc.incoming || i.verifyEntry() != nil {
		return ErrChanged
	}
	if !i.loc.marked {
		return nil
	}
	if unix.Fremovexattr(int(i.loc.file.Fd()), marker) != nil {
		return ErrTransfer
	}
	i.loc.marked = false
	return i.sync()
}

func (i *installer) allowDisk() error {
	if i.loc.incoming || i.loc.marked || i.verifyEntry() != nil {
		return ErrChanged
	}
	if i.loc.accessible {
		return nil
	}
	fd := int(i.loc.file.Fd())
	if n, err := unix.Flistxattr(fd, nil); err != nil || n != 0 || !i.current() {
		return ErrChanged
	}
	acl := accessList(i.slot.a.RuntimeUID, false)
	if unix.Fsetxattr(fd, "system.posix_acl_access", acl[:], unix.XATTR_CREATE) != nil {
		return ErrTransfer
	}
	i.loc.accessible = true
	return i.sync()
}

func (i *installer) verifyInstalled() error {
	if i.loc.incoming || i.loc.marked || !i.loc.accessible || i.verifyEntry() != nil || i.sync() != nil {
		return ErrChanged
	}
	s := i.slot
	if err := s.intact(i.ctx, i.loc, i.staged); err != nil {
		return err
	}
	if err := i.confirmEntry(); err != nil {
		return err
	}
	i.verified = true
	return nil
}

// The final approval may block. Recheck the exact name, receipt, disk
// registration and lease after it returns, before accepting ownership.
func (i *installer) confirmEntry() error {
	s := i.slot
	if i.ctx.Err() != nil || i.verifyEntry() != nil {
		return ErrChanged
	}
	if p := i.prior; p != nil {
		old, err := p.Definition.inspect(p.Approval, s.sys)
		if err != nil || p.Registration.Check(old) != nil {
			return ErrChanged
		}
	}
	reg, err := s.d.inspect(s.a, s.sys)
	if err != nil || i.planned.Check(reg) != nil || !i.current() {
		return ErrChanged
	}
	return nil
}

func (i *installer) Prepare(g migration.Grant) error {
	if i.staged.offer.Grant != g || i.ctx.Err() != nil {
		return ErrTransfer
	}
	if err := i.slot.intact(i.ctx, i.loc, i.staged); err != nil {
		return err
	}
	if err := i.place(); err != nil {
		return err
	}
	if i.ctx.Err() != nil {
		return ErrTransfer
	}
	if err := i.unmark(); err != nil {
		return err
	}
	if i.ctx.Err() != nil {
		return ErrTransfer
	}
	if err := i.allowDisk(); err != nil {
		return err
	}
	return i.verifyInstalled()
}

// PrepareStopped takes no action without native exclusion. It obtains the
// destination ledger lock before installing anything. A successful return
// still means prepared, never owner. Accepting an authenticated handover is
// a separate step after the source relinquishes.
func (s Slot) PrepareStopped(ctx context.Context, l migration.Ledger, peer string, intent migration.Grant, staged Staged, native NativeExclusion) (Registration, error) {
	return s.withDisk(ctx, l, peer, intent, staged, native, func(guard migration.VMGuard, task *installer) error {
		return guard.Prepare(staged.offer.Grant, task)
	})
}

// Retained identifies the original disk at the returning destination.
// The new definition must select a different, empty, approved filename.
type Retained struct {
	Definition   Definition      `json:"-"`
	Approval     Approval        `json:"-"`
	Registration Registration    `json:"-"`
	Grant        migration.Grant `json:"-"`
}

func (r Retained) String() string   { return "[retained VM registration]" }
func (r Retained) GoString() string { return r.String() }

func (s Slot) PrepareReturn(ctx context.Context, l migration.Ledger, peer string, intent migration.Grant, staged Staged, native NativeExclusion, prior Retained) (Registration, error) {
	return s.withDisk(ctx, l, peer, intent, staged, native, func(guard migration.VMGuard, task *installer) error {
		if s.d.portable != prior.Definition.portable || s.d.disk == prior.Definition.disk || s.a.Bytes != prior.Approval.Bytes ||
			s.a.Pool != prior.Approval.Pool {
			return ErrChanged
		}
		held, err := prior.Registration.lockDisk(ctx, prior.Definition, prior.Approval, s.sys)
		if err != nil {
			return err
		}
		task.retained, task.prior = held, &prior
		now, err := prior.Definition.inspect(prior.Approval, s.sys)
		if err != nil {
			return err
		}
		old, err := prior.Registration.Guard(l, intent.Workload, now)
		if err != nil {
			return err
		}
		if !task.current() {
			return ErrChanged
		}
		return guard.PrepareReturn(old, prior.Grant, staged.offer.Grant, task)
	})
}

// AcceptStopped requires a separate authenticated relinquishment from the
// sending owner. Recheck the receipt and contents under native exclusion.
func (s Slot) AcceptStopped(ctx context.Context, l migration.Ledger, peer string, intent migration.Grant, staged Staged, native NativeExclusion, grant migration.Grant) error {
	return s.acceptStopped(ctx, l, peer, intent, staged, native, grant, nil)
}

func (s Slot) acceptStopped(ctx context.Context, l migration.Ledger, peer string, intent migration.Grant, staged Staged, native NativeExclusion, grant migration.Grant, current func() error) error {
	if grant != staged.offer.Grant {
		return ErrTransfer
	}
	_, err := s.withDisk(ctx, l, peer, intent, staged, native, func(guard migration.VMGuard, task *installer) error {
		return guard.Accept(peer, grant, func() error {
			if err := task.verifyInstalled(); err != nil || current == nil {
				return err
			}
			if err := current(); err != nil {
				return err
			}
			return task.confirmEntry()
		})
	})
	return err
}

func (s Slot) withDisk(ctx context.Context, l migration.Ledger, peer string, intent migration.Grant, staged Staged, native NativeExclusion, op func(migration.VMGuard, *installer) error) (Registration, error) {
	if native == nil || ctx.Err() != nil || !s.validOffer(l.Node, peer, intent, staged.offer) ||
		s.parent.Check(staged.parent) != nil || staged.file.Mode != 0600 {
		return Registration{}, ErrTransfer
	}
	var result Registration
	var called bool
	err := native.WithStopped(ctx, s.a, func() error {
		if called {
			return ErrTransfer
		}
		called = true
		dir, err := s.holdDirectory()
		if err != nil {
			return err
		}
		defer dir.Close()
		loc, err := s.locate(ctx, dir, staged.offer)
		if err != nil {
			return err
		}
		defer loc.close()
		if loc.id != staged.file {
			return ErrChanged
		}
		target := staged.file
		target.Mode = 0660
		planned, err := s.sys.inspectPath(s.d, s.a, true, nil, &target)
		if err != nil {
			return err
		}
		guard, err := l.BindVM(intent.Workload, planned.binding)
		if err != nil {
			return ErrTransfer
		}
		task := installer{ctx: ctx, slot: s, staged: staged, dir: dir, loc: loc, planned: planned}
		defer func() {
			if task.retained != nil {
				task.retained.close()
			}
		}()
		if err := op(guard, &task); err != nil {
			return err
		}
		// Even if Prepare was an idempotent ledger replay the disk must
		// still be intact and the registration must still match.
		if !task.verified {
			if err := task.verifyInstalled(); err != nil {
				return err
			}
		}
		if task.confirmEntry() != nil {
			return ErrChanged
		}
		result = planned
		return nil
	})
	if err != nil || result == (Registration{}) || ctx.Err() != nil {
		return Registration{}, ErrTransfer
	}
	return result, nil
}
