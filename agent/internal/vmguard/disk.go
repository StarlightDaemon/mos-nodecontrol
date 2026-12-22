package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"golang.org/x/sys/unix"
)

var (
	ErrRegistration = errors.New("the VM identity or approved raw disk could not be verified")
	ErrPoolAccess   = errors.New("the VM pool root lacks verified ownership or permissions")
	ErrParent       = errors.New("a disk ancestor lacks verified ownership or permissions")
	ErrChanged      = errors.New("the approved VM registration changed")
)

// Approval must come from independent local configuration. Do not fill in
// the identity, path or runtime UID from a peer or untrusted domain XML.
type Approval struct {
	Name, UUID, Bridge string        `json:"-"`
	Pool, RelativeDisk string        `json:"-"`
	Bytes              uint64        `json:"-"`
	RuntimeUID         uint32        `json:"-"`
	Protected          ProtectedRoot `json:"-"`
	Encrypted          bool          `json:"-"` // independently approved active LUKS2 pool
}

func (a Approval) String() string   { return "[local VM approval]" }
func (a Approval) GoString() string { return a.String() }

// Registration is local and valid only for the observed mount and layout.
// A native start needs a fresh comparison under native exclusion as well.
type Registration struct{ binding [32]byte }

func (r Registration) String() string   { return "[VM registration]" }
func (r Registration) GoString() string { return r.String() }

func (r Registration) Check(current Registration) error {
	if r.binding == ([32]byte{}) || r != current {
		return ErrChanged
	}
	return nil
}

// Guard binds an existing approval to the ownership ledger. It creates no
// records. CPU, backup, native interception and transport checks remain
// independent requirements for enabling a migration.
func (r Registration) Guard(l migration.Ledger, workload string, current Registration) (migration.VMGuard, error) {
	if err := r.Check(current); err != nil {
		return migration.VMGuard{}, err
	}
	return l.BindVM(workload, r.binding)
}

type localSystem struct {
	mountinfo  string
	uid, gid   uint32
	immutable  func(int) bool
	protection func(context.Context, string, string, *os.File) mos.Protection
}

func (s localSystem) storageOK(pool string, held *os.File, encrypted bool) bool {
	probe := s.protection
	if probe == nil {
		probe = mos.PinnedPoolProtection
	}
	actual := probe(context.Background(), s.mountinfo, pool, held)
	return encrypted && actual == mos.ActiveLUKS2 || !encrypted && actual == mos.DirectDevice
}

func trustedSystem(a Approval) (localSystem, error) {
	if os.Geteuid() != 0 || filepath.Dir(a.Pool) != "/mnt" || !component.MatchString(filepath.Base(a.Pool)) || !safePath(a.Pool) {
		return localSystem{}, ErrRegistration
	}
	return localSystem{mountinfo: "/proc/self/mountinfo"}, nil
}

func (d Definition) Inspect(a Approval) (Registration, error) {
	sys, err := trustedSystem(a)
	if err != nil {
		return Registration{}, err
	}
	return d.inspect(a, sys)
}

func (d Definition) approved(a Approval) bool {
	if d.digest == ([32]byte{}) || a.Name != d.name || a.UUID != d.id || a.Bridge != d.bridge || a.RuntimeUID == 0 || a.RuntimeUID >= 65534 ||
		a.Bytes < 512 || a.Bytes >= 1<<53 || a.Bytes%512 != 0 || !filepath.IsAbs(a.Pool) || filepath.Clean(a.Pool) != a.Pool ||
		a.Pool == "/" || !safePath("/"+a.RelativeDisk) || filepath.Join(a.Pool, a.RelativeDisk) != d.disk {
		return false
	}
	parts := strings.Split(a.RelativeDisk, "/")
	n := len(parts)
	if p := a.Protected; p != (ProtectedRoot{}) && (!p.usable(a.RuntimeUID) || p.seal == ([32]byte{}) ||
		n != 4 || parts[0] != p.name || parts[1] != "guests") {
		return false
	}
	if n < 3 || n > 8 || parts[n-2] != a.Name || !strings.HasSuffix(parts[n-1], ".raw") {
		return false
	}
	switch parts[0] {
	case "docker", "lxc", "nodecontrol-apps":
		return false
	}
	return true
}

// Read only metadata. Two independently opened paths must name the same
// files and permissions. A writer lock is still needed for an actual copy.
func (d Definition) inspect(a Approval, sys localSystem) (Registration, error) {
	first, e := sys.observe(d, a, false, nil)
	if e != nil {
		return Registration{}, e
	}
	next, e := sys.observe(d, a, false, nil)
	if e != nil {
		return Registration{}, e
	}
	if first != next {
		return Registration{}, ErrChanged
	}
	return next, nil
}

// Bind the inode and birth time as well as the pathname. Guest writes may
// legitimately change modification time and allocated blocks.
type object struct {
	Mount, Inode    uint64
	Birth           int64
	Nanos, UID, GID uint32
	Mode            uint16
}

func identify(fd int, dir bool, size uint64) (object, error) {
	var st unix.Statx_t
	const need = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_MNT_ID | unix.STATX_INO | unix.STATX_BTIME | unix.STATX_UID | unix.STATX_GID | unix.STATX_SIZE | unix.STATX_NLINK
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, need, &st); err != nil || st.Mask&need != need || st.Btime.Sec <= 0 || st.Ino == 0 || st.Mnt_id == 0 {
		return object{}, ErrRegistration
	}
	if dir {
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return object{}, ErrRegistration
		}
	} else if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != size {
		return object{}, ErrRegistration
	}
	return object{st.Mnt_id, st.Ino, st.Btime.Sec, st.Btime.Nsec, st.Uid, st.Gid, st.Mode & 07777}, nil
}

// Open a path-only descriptor first. Never open a device, FIFO or socket
// for I/O while examining a proposed disk.
func heldChild(parent int, name string, dir bool, size uint64) (*os.File, object, error) {
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, object{}, ErrRegistration
	}
	defer unix.Close(fd)
	obj, err := identify(fd, dir, size)
	if err != nil {
		return nil, object{}, err
	}
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", fd), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, object{}, ErrRegistration
	}
	again, err := identify(int(f.Fd()), dir, size)
	if err != nil || again != obj {
		f.Close()
		return nil, object{}, ErrChanged
	}
	return f, obj, nil
}

// A directory-only observation binds the approved destination before a
// disk exists. If requested, keep a duplicate of the last verified handle.
// Never resolve an incoming file against a path that a peer supplies.
func (s localSystem) observe(d Definition, a Approval, directoryOnly bool, keep **os.File) (Registration, error) {
	return s.inspectPath(d, a, directoryOnly, keep, nil)
}

// The installer can calculate the binding of a staged file after rename
// before it takes the destination ledger lock. This value is provisional.
// Check the live registration inside the lock and again before acceptance.
func (s localSystem) inspectPath(d Definition, a Approval, directoryOnly bool, keep **os.File, planned *object) (Registration, error) {
	if !d.approved(a) || a.RuntimeUID == s.uid {
		return Registration{}, ErrRegistration
	}
	root, mount, obj, err := s.openPool(a.Pool)
	if err != nil {
		return Registration{}, ErrRegistration
	}
	defer root.Close()
	fd := int(root.Fd())
	protected := a.Protected != (ProtectedRoot{})
	if protected {
		if _, err := s.checkRoot(root, mount, obj, a.Protected, a.RuntimeUID); err != nil {
			return Registration{}, err
		}
	} else if obj.UID != s.uid || obj.GID != s.gid || !accessOK(fd, obj.Mode, a.RuntimeUID, true, false) {
		return Registration{}, ErrPoolAccess
	}
	objects := []object{obj}
	parts := strings.Split(a.RelativeDisk, "/")
	for i, c := range parts {
		directory := i < len(parts)-1
		if !directory && directoryOnly {
			break
		}
		f, child, e := heldChild(fd, c, directory, a.Bytes)
		if e != nil {
			return Registration{}, e
		}
		defer f.Close()
		fd = int(f.Fd())
		dedicated := i >= len(parts)-3 || protected
		if i == 0 && protected && (child != a.Protected.folder || !s.locked(fd)) {
			return Registration{}, ErrProtection
		}
		if child.Mount != obj.Mount || child.UID != s.uid || child.GID != s.gid || !accessOK(fd, child.Mode, a.RuntimeUID, directory, dedicated) {
			if directory {
				return Registration{}, ErrParent
			}
			return Registration{}, ErrRegistration
		}
		objects = append(objects, child)
	}
	if planned != nil {
		if !directoryOnly || keep != nil || planned.Mount != obj.Mount || planned.UID != s.uid || planned.GID != s.gid || planned.Mode != 0660 {
			return Registration{}, ErrRegistration
		}
		objects = append(objects, *planned)
	}
	if !s.storageOK(a.Pool, root, a.Encrypted) {
		return Registration{}, ErrChanged
	}
	again, err := mos.PinnedPoolRecord(s.mountinfo, a.Pool, root)
	if err != nil || again != mount {
		return Registration{}, ErrChanged
	}
	if protected {
		if _, err := s.checkRoot(root, mount, obj, a.Protected, a.RuntimeUID); err != nil {
			return Registration{}, ErrChanged
		}
	}
	raw, err := json.Marshal(struct {
		Definition [32]byte
		Mount      string
		Objects    []object
		Runtime    uint32
		Bytes      uint64
		Protected  string `json:",omitempty"`
		Encrypted  bool   `json:",omitempty"`
	}{d.digest, mount, objects, a.RuntimeUID, a.Bytes, a.Protected.binding(), a.Encrypted})
	if err != nil {
		return Registration{}, ErrRegistration
	}
	if keep != nil {
		duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return Registration{}, ErrRegistration
		}
		*keep = os.NewFile(uintptr(duplicate), "verified local VM resource")
	}
	return Registration{binding: sha256.Sum256(raw)}, nil
}
