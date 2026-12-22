package vmguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

var (
	ErrOccupied = errors.New("the requested VM disk location is not empty")
	ErrCapacity = errors.New("could not verify enough free space for the incoming VM disk")
)

// Slot binds a locally approved, empty disk location. It conveys no right
// to touch a pre-existing disk, including a former owner's retained disk.
type Slot struct {
	parent Registration
	d      Definition
	a      Approval
	sys    localSystem
}

func (s Slot) String() string   { return "[local VM destination]" }
func (s Slot) GoString() string { return s.String() }

func (d Definition) EmptySlot(a Approval) (Slot, error) {
	sys, err := trustedSystem(a)
	if err != nil {
		return Slot{}, err
	}
	return d.emptySlot(a, sys)
}

func (d Definition) emptySlot(a Approval, sys localSystem) (Slot, error) {
	if d.HostCPU() {
		return Slot{}, ErrTransfer
	}
	parent, err := sys.observe(d, a, true, nil)
	if err != nil {
		return Slot{}, err
	}
	s := Slot{parent, d, a, sys}
	dir, err := s.holdDirectory()
	if err != nil {
		return Slot{}, err
	}
	defer dir.Close()
	if !s.vacant(dir) {
		return Slot{}, ErrOccupied
	}
	return s, nil
}

func (s Slot) holdDirectory() (*os.File, error) {
	var dir *os.File
	current, err := s.sys.observe(s.d, s.a, true, &dir)
	if err != nil {
		return nil, err
	}
	if s.parent.Check(current) != nil {
		dir.Close()
		return nil, ErrChanged
	}
	if unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		dir.Close()
		return nil, ErrBusy
	}
	return dir, nil
}

func (s Slot) vacant(dir *os.File) bool {
	var st unix.Stat_t
	return unix.Fstatat(int(dir.Fd()), filepath.Base(s.a.RelativeDisk), &st, unix.AT_SYMLINK_NOFOLLOW) == unix.ENOENT
}

// DiskFetch is implemented by the trusted transport. Authenticate the
// pinned source, authorize the signed request for exactly this transaction,
// honor context cancellation and refuse redirects. The peer cannot choose
// the endpoint or a local file. This package makes no network connection.
type DiskFetch func(context.Context, migration.Grant, http.Header) (*http.Response, error)

// Staged is a receipt for a verified, private and still inert copy. It
// cannot grant ownership, enable QEMU access or replace any existing disk.
type Staged struct {
	parent Registration
	offer  DiskOffer
	file   object
}

func (r Staged) String() string   { return "[verified temporary VM disk]" }
func (r Staged) GoString() string { return r.String() }

const marker = "user.nodecontrol.staged-v1"

func stageName(g migration.Grant) string { return ".nodecontrol-" + g.Transaction + ".incoming" }

// A copied marker must not authorize a different object or a different
// transfer. File size and timestamps other than birth time may change as
// more bytes arrive. The directory and its access list are independently
// rechecked before every attempt.
func (s Slot) mark(offer DiskOffer, obj object) [32]byte {
	raw, _ := json.Marshal(struct {
		Slot  [32]byte
		Offer DiskOffer
		File  object
	}{s.parent.binding, offer, obj})
	return sha256.Sum256(raw)
}

func (s Slot) inspectStage(f *os.File, offer DiskOffer, fresh bool) (object, error) {
	fd := int(f.Fd())
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Size < 0 || st.Size > offer.Manifest.Length || (fresh && st.Size != 0) {
		return object{}, ErrTransfer
	}
	obj, err := identify(fd, false, uint64(st.Size))
	if err != nil || obj.UID != s.sys.uid || obj.GID != s.sys.gid || obj.Mode != 0600 {
		return object{}, ErrRegistration
	}
	want := s.mark(offer, obj)
	if fresh && unix.Fsetxattr(fd, marker, want[:], unix.XATTR_CREATE) != nil {
		return object{}, ErrTransfer
	}
	var attrs [128]byte
	n, err := unix.Flistxattr(fd, attrs[:])
	if err != nil || string(attrs[:n]) != marker+"\x00" {
		return object{}, ErrRegistration
	}
	var found [sha256.Size]byte
	n, err = unix.Fgetxattr(fd, marker, found[:])
	if err != nil || n != len(found) || !bytes.Equal(found[:], want[:]) {
		return object{}, ErrChanged
	}
	return obj, nil
}

func (s Slot) openStage(dir *os.File, offer DiskOffer) (*os.File, object, error) {
	name := stageName(offer.Grant)
	parent := int(dir.Fd())
	var present unix.Stat_t
	if err := unix.Fstatat(parent, name, &present, unix.AT_SYMLINK_NOFOLLOW); err == unix.ENOENT {
		if !capacity(dir, s.a.Bytes) {
			return nil, object{}, ErrCapacity
		}
	} else if err != nil {
		return nil, object{}, ErrRegistration
	}
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags:   unix.O_RDWR | unix.O_CLOEXEC | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW,
		Mode:    0600,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	var file *os.File
	var expected object
	fresh := err == nil
	if fresh {
		file = os.NewFile(uintptr(fd), "incoming VM disk")
	} else if err == unix.EEXIST {
		// Check type and ownership on a path-only descriptor before
		// reopening a previous file for I/O. Never follow an alias.
		path, e := unix.Openat2(parent, name, &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
		})
		if e != nil {
			return nil, object{}, ErrRegistration
		}
		pin := os.NewFile(uintptr(path), "previous VM transfer")
		defer pin.Close()
		var st unix.Stat_t
		if unix.Fstat(path, &st) != nil || st.Size < 0 || st.Size > offer.Manifest.Length {
			return nil, object{}, ErrRegistration
		}
		expected, e = identify(path, false, uint64(st.Size))
		if e != nil || expected.Mode != 0600 || expected.UID != s.sys.uid || expected.GID != s.sys.gid {
			return nil, object{}, ErrRegistration
		}
		file, e = os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", path), os.O_RDWR|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
		if e != nil {
			return nil, object{}, ErrRegistration
		}
	} else {
		return nil, object{}, ErrRegistration
	}
	fail := func(e error) (*os.File, object, error) { file.Close(); return nil, object{}, e }
	if unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return fail(ErrBusy)
	}
	obj, err := s.inspectStage(file, offer, fresh)
	if err != nil {
		return fail(err)
	}
	if !fresh && obj != expected {
		return fail(ErrChanged)
	}
	if fresh && (file.Sync() != nil || dir.Sync() != nil) {
		return fail(ErrTransfer)
	}
	return file, obj, nil
}

func capacity(f *os.File, length uint64) bool {
	fd := int(f.Fd())
	var fs unix.Statfs_t
	var st unix.Stat_t
	if unix.Fstatfs(fd, &fs) != nil || unix.Fstat(fd, &st) != nil || st.Blocks < 0 || st.Size < 0 || fs.Bsize <= 0 {
		return false
	}
	var allocated uint64
	if st.Mode&unix.S_IFMT == unix.S_IFREG {
		allocated = uint64(min(st.Blocks, st.Size/512))
	}
	return enoughSpace(length, allocated, fs.Bavail, uint64(fs.Bsize))
}

// A sparse file's logical length is not a reservation. Round up to whole
// filesystem blocks without multiplying a possibly huge free-block count.
func enoughSpace(length, sectors, available, blockSize uint64) bool {
	if length == 0 || length%512 != 0 || blockSize == 0 || sectors > length/512 {
		return false
	}
	missing := length - sectors*512
	return missing == 0 || available >= 1+(missing-1)/blockSize
}

func (s Slot) validOffer(local, peer string, intent migration.Grant, in DiskOffer) bool {
	if local != intent.Destination || peer != intent.Source || !intent.ValidVMIntent() {
		return false
	}
	approved, err := s.d.offer(s.a, intent, in.Manifest)
	return err == nil && approved == in
}

// Receive requires a locally approved intent and the authenticated sending
// identity separately. Nothing goes to a guest or a running service.
func (s Slot) Receive(ctx context.Context, local, peer string, intent migration.Grant, in DiskOffer, fetch DiskFetch) (Staged, error) {
	if fetch == nil {
		return Staged{}, ErrTransfer
	}
	return s.stageDisk(ctx, local, peer, intent, in, func(f *os.File) error {
		return artifact.ReceiveFrom(ctx, f, in.Manifest, func(ctx context.Context, h http.Header) (*http.Response, error) {
			return fetch(ctx, in.Grant, h)
		})
	})
}

func (s Slot) stageDisk(ctx context.Context, local, peer string, intent migration.Grant, in DiskOffer, store func(*os.File) error) (Staged, error) {
	if ctx.Err() != nil || store == nil || !s.validOffer(local, peer, intent, in) {
		return Staged{}, ErrTransfer
	}
	dir, err := s.holdDirectory()
	if err != nil {
		return Staged{}, err
	}
	defer dir.Close()
	if !s.vacant(dir) {
		return Staged{}, ErrOccupied
	}
	f, obj, err := s.openStage(dir, in)
	if err != nil {
		return Staged{}, err
	}
	defer f.Close()
	if !capacity(f, s.a.Bytes) {
		return Staged{}, ErrCapacity
	}
	if err = store(f); err != nil {
		if ctx.Err() != nil {
			return Staged{}, ctx.Err()
		}
		return Staged{}, ErrTransfer
	}
	// The verified descriptor, current directory entry and approved mount
	// must still identify exactly the object we staged.
	current, e := s.sys.observe(s.d, s.a, true, nil)
	if e != nil || s.parent.Check(current) != nil || !s.vacant(dir) {
		return Staged{}, ErrChanged
	}
	again, now, e := heldChild(int(dir.Fd()), stageName(intent), false, s.a.Bytes)
	if e != nil {
		return Staged{}, ErrChanged
	}
	defer again.Close()
	checked, e := s.inspectStage(again, in, false)
	if e != nil || now != obj || checked != obj || dir.Sync() != nil {
		return Staged{}, ErrChanged
	}
	return Staged{s.parent, in, obj}, nil
}
