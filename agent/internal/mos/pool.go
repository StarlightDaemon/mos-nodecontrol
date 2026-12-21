package mos

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// A pool that holds this server's state keeps its plugin folder: once the
// agent knows its identity lives there, OpenPoolDir never creates a new
// `.mos-nodecontrol` on it (OL-062, D-052). If that folder was renamed or
// moved away, every caller gets ErrPrivateFolderMissing instead of a fresh,
// empty folder that would stand in the way of putting the old one back.
var (
	keptMu sync.Mutex
	kept   = map[string]bool{}
)

var ErrPrivateFolderMissing = errors.New("the plugin's folder .mos-nodecontrol is missing from the pool that holds this server's state; it was renamed, moved or deleted. Put it back and restart the plugin; MOS NodeControl does not create a new one there")

// KeepPrivateFolder records that pool holds this server's state.
func KeepPrivateFolder(pool string) {
	if pool == "" {
		return
	}
	keptMu.Lock()
	kept[filepath.Clean(pool)] = true
	keptMu.Unlock()
}

// CheckPrivateFolder returns ErrPrivateFolderMissing when pool keeps its
// plugin folder and that folder is not there, so a caller about to create a
// folder below it by path name stops instead of making a fresh one.
func CheckPrivateFolder(pool string) error {
	if pool == "" || !privateFolderKept(pool) {
		return nil
	}
	st, err := os.Lstat(filepath.Join(pool, ".mos-nodecontrol"))
	if err != nil || !st.IsDir() {
		return ErrPrivateFolderMissing
	}
	return nil
}

func privateFolderKept(pool string) bool {
	keptMu.Lock()
	defer keptMu.Unlock()
	return kept[filepath.Clean(pool)]
}

// PoolDir holds a verified mount and an independently pinned private
// subdirectory. File creation below Path stays on the open filesystem.
type PoolDir struct {
	mount, dir      *os.File
	mountinfo, pool string
}

func (p *PoolDir) Path() string  { return fmt.Sprintf("/proc/self/fd/%d/.", p.dir.Fd()) }
func (p *PoolDir) Mounted() bool { return MatchesMount(p.mountinfo, p.pool, p.mount) }
func (p *PoolDir) Close()        { p.dir.Close(); p.mount.Close() }

func OpenPoolDir(mountinfo, pool, child string) (*PoolDir, error) {
	if child != "tasks" && child != "logs" && child != "transfers" && child != "identity" {
		return nil, errors.New("unknown private pool directory")
	}
	anchor, err := os.Open(pool)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			anchor.Close()
		}
	}()
	if !MatchesMount(mountinfo, pool, anchor) {
		return nil, errors.New("configured pool is unavailable")
	}
	var parent *os.File
	if privateFolderKept(pool) {
		parent, err = existingChild(anchor, ".mos-nodecontrol")
	} else {
		parent, err = privateChild(anchor, ".mos-nodecontrol")
	}
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	dir, err := privateChild(parent, child)
	if err != nil {
		return nil, err
	}
	if child == "transfers" || child == "identity" {
		st, e := dir.Stat()
		if e != nil || st.Mode().Perm()&0077 != 0 {
			dir.Close()
			return nil, errors.New("node storage must be private")
		}
	}
	ok = true
	return &PoolDir{anchor, dir, mountinfo, pool}, nil
}
func privateChild(parent *os.File, name string) (*os.File, error) {
	if err := syscall.Mkdirat(int(parent.Fd()), name, 0700); err != nil && err != syscall.EEXIST {
		return nil, err
	}
	return existingChild(parent, name)
}

// existingChild opens and checks name below parent without creating it.
func existingChild(parent *os.File, name string) (*os.File, error) {
	fd := int(parent.Fd())
	// A bind mount inside the private directory must not redirect a
	// transfer or a state write, even when it uses the same filesystem.
	child, err := unix.Openat2(fd, name, &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err == syscall.ENOENT && name == ".mos-nodecontrol" {
		return nil, ErrPrivateFolderMissing
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(child), name)
	var st syscall.Stat_t
	if err := syscall.Fstat(child, &st); err != nil {
		f.Close()
		return nil, err
	}
	if st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		f.Close()
		return nil, errors.New("unsafe pool state directory ownership or permissions")
	}
	return f, nil
}
