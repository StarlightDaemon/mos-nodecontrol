package vmguard

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

const accessKey = "system.posix_acl_access"

type socketRoot struct {
	host localSystem
	base string
}

func (r socketRoot) open() (*os.File, object, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, r.base, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, object{}, ErrObservation
	}
	dir := os.NewFile(uintptr(fd), "VM socket root")
	o, err := identify(fd, true, 0)
	if err != nil || !privateObject(dir, o, r.host, 0711) {
		dir.Close()
		return nil, object{}, ErrObservation
	}
	return dir, o, nil
}

// The root is preprovisioned. Never adopt an existing request directory,
// even if empty. A stale job needs independent local recovery.
type socketDirectory struct {
	socketRequest
	root              socketRoot
	folder            string
	parent, dir       *os.File
	base, job, record object
	creator           bool
}

// Only a new owner may create a grant. An interrupted job can be
// opened under the same exclusive lock only to take access away.
func (r socketRoot) lock(q socketRequest, create bool) (*socketDirectory, error) {
	folder, err := socketFolder(r.base, q.request)
	if err != nil {
		return nil, ErrObservation
	}
	parent, base, err := r.open()
	if err != nil {
		return nil, err
	}
	fd := int(parent.Fd())
	d := &socketDirectory{socketRequest: q, root: r, folder: folder, parent: parent, base: base, creator: create}
	var st unix.Stat_t
	if create && (unix.Fstatat(fd, d.recordName(), &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT || unix.Mkdirat(fd, folder, 0700) != nil) {
		parent.Close()
		return nil, ErrObservation
	}
	dir, job, err := heldChild(fd, folder, true, 0)
	if err != nil || job.Mount != base.Mount || job.UID != r.host.uid || job.GID != r.host.gid ||
		unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		if dir != nil {
			dir.Close()
		}
		parent.Close()
		return nil, ErrObservation
	}
	d.dir, d.job = dir, job
	d.job.Mode = 0700
	if create {
		if !privateObject(dir, job, r.host, 0700) || d.writeRecord() != nil || d.recheck(0) != nil {
			d.release()
			return nil, ErrObservation
		}
	} else if d.record, err = d.readRecord(); err != nil {
		d.release()
		return nil, ErrObservation
	}
	return d, nil
}

func (d *socketDirectory) release() {
	d.dir.Close()
	d.parent.Close()
}

func (d *socketDirectory) file(name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", d.dir.Fd(), name)
}

func (d *socketDirectory) recheck(access uint16) error {
	return d.checkMask(access, access)
}

func (d *socketDirectory) checkMask(access, mask uint16) error {
	parent, base, err := d.root.open()
	if err != nil {
		return ErrObservation
	}
	defer parent.Close()
	if base != d.base || !d.recordOK() {
		return ErrObservation
	}
	dir, job, err := heldChild(int(parent.Fd()), d.folder, true, 0)
	if err != nil {
		return ErrObservation
	}
	defer dir.Close()
	want := d.job
	want.Mode = 0700 | mask<<3
	if job != want {
		return ErrObservation
	}
	if access == 0 {
		if !privateObject(dir, job, d.root.host, 0700) {
			return ErrObservation
		}
		return nil
	}
	var list [256]byte
	var acl [44]byte
	fd := int(dir.Fd())
	n, e := unix.Flistxattr(fd, list[:])
	if e != nil || string(list[:n]) != accessKey+"\x00" {
		return ErrObservation
	}
	n, e = unix.Fgetxattr(fd, accessKey, acl[:])
	if e != nil || n != len(acl) || access != d.access() || acl != maskedAccess(d.uid, 7, access, mask) {
		return ErrObservation
	}
	return nil
}

// Permit only traversal on the source. The isolated receiving process
// needs create permission until it has bound both sockets.
func (d *socketDirectory) grant(access uint16) error {
	if !d.creator || access != d.access() || d.recheck(0) != nil {
		return ErrObservation
	}
	acl := namedAccess(d.uid, 7, access)
	if unix.Fsetxattr(int(d.dir.Fd()), accessKey, acl[:], unix.XATTR_CREATE) != nil {
		return ErrObservation
	}
	return d.recheck(access)
}

// Revoke on the original pinned directory, including after a rename.
// Do not follow a replacement or modify any socket while access is open.
func (d *socketDirectory) revoke() error {
	fd := int(d.dir.Fd())
	// Clear the mask before removing the ACL. Otherwise the old
	// mask can briefly become effective owning-group access.
	if unix.Fchmod(fd, 0700) != nil {
		return ErrObservation
	}
	if err := unix.Fremovexattr(fd, accessKey); err != nil && err != unix.ENODATA {
		return ErrObservation
	}
	return d.recheck(0)
}

func (d *socketDirectory) pairOnly() bool {
	f, err := os.Open(d.file("."))
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(3)
	if err != nil || len(names) != 2 {
		return false
	}
	sort.Strings(names)
	return names[0] == "disk" && names[1] == "mem"
}

func (d *socketDirectory) socket(name string, source bool) (object, error) {
	var st unix.Statx_t
	const need = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_MNT_ID | unix.STATX_INO | unix.STATX_BTIME | unix.STATX_UID | unix.STATX_GID | unix.STATX_NLINK
	if (name != "mem" && name != "disk") || unix.Statx(int(d.dir.Fd()), name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, need, &st) != nil ||
		st.Mask&need != need || st.Btime.Sec <= 0 || st.Ino == 0 || st.Mnt_id != d.job.Mount || st.Mode&unix.S_IFMT != unix.S_IFSOCK ||
		st.Mode&07000 != 0 || st.Nlink != 1 {
		return object{}, ErrObservation
	}
	uid, gid := d.uid, d.gid
	if source {
		uid, gid = d.root.host.uid, d.root.host.gid
	}
	if st.Uid != uid || st.Gid != gid {
		return object{}, ErrObservation
	}
	return object{st.Mnt_id, st.Ino, st.Btime.Sec, st.Btime.Nsec, st.Uid, st.Gid, st.Mode & 07777}, nil
}

func (d *socketDirectory) path(name string) string {
	return filepath.Join(d.root.base, d.folder, name)
}
