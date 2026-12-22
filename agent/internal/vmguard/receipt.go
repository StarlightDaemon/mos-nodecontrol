package vmguard

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

// Keep an independent, private receipt across the rename and the transition
// to the approved ACL. No path, credentials or disk bytes are stored in it.
func receiptName(g migration.Grant) string { return ".nodecontrol-" + g.Transaction + ".receipt" }

func (s Slot) checkReceipt(dir *os.File, staged Staged, create bool) error {
	name := receiptName(staged.offer.Grant)
	want := s.mark(staged.offer, staged.file)
	if create {
		fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
			Flags: unix.O_WRONLY | unix.O_CLOEXEC | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW, Mode: 0600,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
		})
		if err == nil {
			f := os.NewFile(uintptr(fd), "VM stage receipt")
			n, werr := f.Write(want[:])
			serr := f.Sync()
			cerr := f.Close()
			if werr != nil || n != len(want) || serr != nil || cerr != nil || dir.Sync() != nil {
				return ErrTransfer
			}
		} else if err != unix.EEXIST {
			return ErrTransfer
		}
	}
	f, obj, err := heldChild(int(dir.Fd()), name, false, uint64(len(want)))
	if err != nil {
		return ErrChanged
	}
	defer f.Close()
	if obj.UID != s.sys.uid || obj.GID != s.sys.gid || obj.Mode != 0600 || obj.Mount != staged.file.Mount {
		return ErrChanged
	}
	if n, e := unix.Flistxattr(int(f.Fd()), nil); e != nil || n != 0 {
		return ErrChanged
	}
	var got [32]byte
	if _, err := io.ReadFull(f, got[:]); err != nil || got != want {
		return ErrChanged
	}
	if create && (f.Sync() != nil || dir.Sync() != nil) {
		return ErrTransfer
	}
	return nil
}

type location struct {
	*diskLease
	id                           object
	incoming, marked, accessible bool
}

// Exactly one name is permitted. An independently created disk or a
// remnant with no independent receipt never becomes a recovery candidate.
func (s Slot) locate(ctx context.Context, dir *os.File, offer DiskOffer) (location, error) {
	tmp, final := stageName(offer.Grant), filepath.Base(s.a.RelativeDisk)
	incoming := s.vacant(dir)
	path := tmp
	if !incoming {
		var st unix.Stat_t
		if unix.Fstatat(int(dir.Fd()), tmp, &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
			return location{}, ErrOccupied
		}
		path = final
	}
	f, obj, err := heldChild(int(dir.Fd()), path, false, s.a.Bytes)
	if err != nil {
		return location{}, ErrChanged
	}
	fail := func() (location, error) { f.Close(); return location{}, ErrChanged }
	if obj.UID != s.sys.uid || obj.GID != s.sys.gid {
		return fail()
	}
	fd := int(f.Fd())
	if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		f.Close()
		return location{}, ErrBusy
	}
	loc := location{id: obj, incoming: incoming}
	var attrs [128]byte
	n, err := unix.Flistxattr(fd, attrs[:])
	if err != nil {
		return fail()
	}
	switch {
	case obj.Mode == 0600 && string(attrs[:n]) == marker+"\x00":
		id, e := s.inspectStage(f, offer, false)
		if e != nil || id != obj {
			return fail()
		}
		loc.marked = true
	case !incoming && obj.Mode == 0600 && n == 0:
		// A crash between removing our marker and installing the ACL.
	case !incoming && accessOK(fd, obj.Mode, s.a.RuntimeUID, false, true):
		loc.accessible = true
		loc.id.Mode = 0600 // the original staging identity in the receipt
	default:
		return fail()
	}
	// Only the completed file may cross into installation. Keep its
	// lease through the rename, access changes and ownership decision.
	loc.diskLease, err = leaseDisk(ctx, f, int64(s.a.Bytes))
	if err != nil {
		f.Close()
		return location{}, ErrBusy
	}
	return loc, nil
}

func (s Slot) intact(ctx context.Context, loc location, staged Staged) error {
	if s.parent.Check(staged.parent) != nil || loc.id != staged.file || !loc.current() {
		return ErrChanged
	}
	f := loc.file
	before, err := diskStamp(f, s.a.Bytes)
	if err != nil {
		return ErrChanged
	}
	m, err := hashDisk(ctx, loc.section(), s.a.Bytes)
	if err != nil || m != staged.offer.Manifest {
		return ErrTransfer
	}
	after, err := diskStamp(f, s.a.Bytes)
	if err != nil || before != after {
		return ErrChanged
	}
	current, err := s.sys.observe(s.d, s.a, true, nil)
	if err != nil || s.parent.Check(current) != nil || !loc.current() {
		return ErrChanged
	}
	return nil
}

// RecoverInstalled reads evidence only. Supply the independently approved
// intent and saved offer. Never infer consent from a file on disk.
func (d Definition) RecoverInstalled(ctx context.Context, a Approval, local, peer string, intent migration.Grant, offer DiskOffer) (Slot, Staged, error) {
	sys, err := trustedSystem(a)
	if err != nil {
		return Slot{}, Staged{}, err
	}
	return d.recoverInstalled(ctx, a, local, peer, intent, offer, sys)
}

func (d Definition) recoverInstalled(ctx context.Context, a Approval, local, peer string, intent migration.Grant, offer DiskOffer, sys localSystem) (Slot, Staged, error) {
	s := Slot{d: d, a: a, sys: sys}
	if ctx.Err() != nil || !s.validOffer(local, peer, intent, offer) {
		return Slot{}, Staged{}, ErrTransfer
	}
	parent, err := sys.observe(d, a, true, nil)
	if err != nil {
		return Slot{}, Staged{}, err
	}
	s.parent = parent
	dir, err := s.holdDirectory()
	if err != nil {
		return Slot{}, Staged{}, err
	}
	defer dir.Close()
	loc, err := s.locate(ctx, dir, offer)
	if err != nil {
		return Slot{}, Staged{}, err
	}
	defer loc.close()
	staged := Staged{parent, offer, loc.id}
	if s.checkReceipt(dir, staged, false) != nil || s.intact(ctx, loc, staged) != nil {
		return Slot{}, Staged{}, ErrChanged
	}
	return s, staged, nil
}
