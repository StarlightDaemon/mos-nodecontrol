package vmguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"golang.org/x/sys/unix"
)

var ErrProtection = errors.New("verify the approved immutable VM folder directly under the selected pool")

// ProtectedRoot is a local review of one existing directory. Its identity
// is independent of the domain XML. A zero value requires the ordinary
// root-owned pool. Never infer this choice from a caller-supplied pathname.
type ProtectedRoot struct {
	name     string
	uid, gid uint32
	seal     [32]byte
	folder   object
}

// NeedsProtection checks the selected pool alone. It never infers ownership
// of a guest disk. InspectProtectedRoot is an independent subsequent check.
func NeedsProtection(pool string, uid, gid uint32) (bool, error) {
	s, err := trustedSystem(Approval{Pool: pool})
	if err != nil {
		return false, err
	}
	return s.needsProtection(pool, uid, gid)
}

func (s localSystem) needsProtection(pool string, uid, gid uint32) (bool, error) {
	root, mount, obj, err := s.openPool(pool)
	if err != nil {
		return false, err
	}
	defer root.Close()
	fd := int(root.Fd())
	if !accessOK(fd, obj.Mode, 0, true, false) {
		return false, ErrPoolAccess
	}
	again, e := mos.PinnedPoolRecord(s.mountinfo, pool, root)
	now, err := identify(fd, true, 0)
	if e != nil || err != nil || again != mount || now != obj {
		return false, ErrChanged
	}
	if obj.UID == s.uid && obj.GID == s.gid {
		return false, nil
	}
	if uid == 0 || gid == 0 || uid >= 65534 || gid >= 65534 || uid != obj.UID || gid != obj.GID {
		return false, ErrPoolAccess
	}
	return true, nil
}

func (p ProtectedRoot) String() string   { return "[protected VM folder]" }
func (p ProtectedRoot) GoString() string { return p.String() }

func (p ProtectedRoot) usable(runtime uint32) bool {
	return component.MatchString(p.name) && p.name != "docker" && p.name != "lxc" && p.name != "nodecontrol-apps" &&
		p.uid > 0 && p.gid > 0 && p.uid < 65534 && p.gid < 65534 && runtime > 0 && runtime < 65534 && runtime != p.uid
}

// InspectProtectedRoot is read-only. The local administrator must supply
// the expected MOS pool owner and QEMU account independently. A successful
// review confers no right to create a folder, change flags or start a VM.
func InspectProtectedRoot(pool, name string, uid, gid, runtime uint32) (ProtectedRoot, error) {
	sys, err := trustedSystem(Approval{Pool: pool})
	if err != nil {
		return ProtectedRoot{}, err
	}
	return sys.protectedRoot(pool, ProtectedRoot{name: name, uid: uid, gid: gid}, runtime)
}

func (s localSystem) protectedRoot(pool string, p ProtectedRoot, runtime uint32) (ProtectedRoot, error) {
	if !p.usable(runtime) || runtime == s.uid || p.seal != ([32]byte{}) {
		return ProtectedRoot{}, ErrProtection
	}
	root, mount, obj, err := s.openPool(pool)
	if err != nil {
		return ProtectedRoot{}, err
	}
	defer root.Close()
	first, err := s.checkRoot(root, mount, obj, p, runtime)
	if err != nil {
		return ProtectedRoot{}, err
	}
	again, e := mos.PinnedPoolRecord(s.mountinfo, pool, root)
	if e != nil || again != mount {
		return ProtectedRoot{}, ErrChanged
	}
	second, err := s.checkRoot(root, mount, obj, p, runtime)
	if err != nil || first != second {
		return ProtectedRoot{}, ErrChanged
	}
	return first, nil
}

func (s localSystem) openPool(pool string) (*os.File, string, object, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, pool, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, "", object{}, ErrRegistration
	}
	root := os.NewFile(uintptr(fd), "VM pool")
	mount, err := mos.PinnedPoolRecord(s.mountinfo, pool, root)
	obj, e := identify(fd, true, 0)
	if err != nil || e != nil {
		root.Close()
		return nil, "", object{}, ErrRegistration
	}
	return root, mount, obj, nil
}

// Both checks use the same descriptor. The kernel must report support for
// the immutable bit. A read-only mode, sticky bit or append-only flag is
// insufficient. Never set or clear an inode flag here.
func immutableDirectory(fd int) bool {
	var st unix.Statx_t
	if unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &st) != nil ||
		st.Mask&unix.STATX_TYPE == 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR ||
		st.Attributes_mask&unix.STATX_ATTR_IMMUTABLE == 0 ||
		st.Attributes&(unix.STATX_ATTR_IMMUTABLE|unix.STATX_ATTR_APPEND) != unix.STATX_ATTR_IMMUTABLE {
		return false
	}
	const immutable, appendOnly = 0x10, 0x20 // FS_IMMUTABLE_FL, FS_APPEND_FL from linux/fs.h
	flags, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
	return err == nil && flags&(immutable|appendOnly) == immutable
}

// MOS can assign the mount root to its service account. Require an
// immutable direct child before descending into that account's directory.
// Only root may own the child. The runtime has traversal alone.
func (s localSystem) checkRoot(root *os.File, mount string, obj object, p ProtectedRoot, runtime uint32) (ProtectedRoot, error) {
	if !p.usable(runtime) || runtime == s.uid {
		return ProtectedRoot{}, ErrProtection
	}
	fd := int(root.Fd())
	current, err := identify(fd, true, 0)
	if err != nil || current != obj || obj.UID != p.uid || obj.GID != p.gid || !accessOK(fd, obj.Mode, runtime, true, false) {
		return ProtectedRoot{}, ErrPoolAccess
	}
	dir, child, err := heldChild(fd, p.name, true, 0)
	if err != nil {
		return ProtectedRoot{}, ErrProtection
	}
	defer dir.Close()
	childFD := int(dir.Fd())
	if child.Mount != obj.Mount || child.UID != s.uid || child.GID != s.gid ||
		!s.locked(childFD) || !accessOK(childFD, child.Mode, runtime, true, true) {
		return ProtectedRoot{}, ErrProtection
	}
	raw, _ := json.Marshal(struct {
		Protocol, Mount, Name string
		Pool, Directory       object
		Runtime               uint32
	}{"nodecontrol/protected-vm-root/1", mount, p.name, obj, child, runtime})
	seal := sha256.Sum256(raw)
	if p.seal != ([32]byte{}) && (p.seal != seal || p.folder != child) {
		return ProtectedRoot{}, ErrChanged
	}
	p.seal = seal
	p.folder = child
	return p, nil
}

func (s localSystem) locked(fd int) bool {
	if s.immutable != nil {
		return s.immutable(fd)
	}
	return immutableDirectory(fd)
}

func (p ProtectedRoot) binding() string {
	if p == (ProtectedRoot{}) {
		return ""
	}
	return hex.EncodeToString(p.seal[:])
}
