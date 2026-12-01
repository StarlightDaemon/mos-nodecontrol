package mos

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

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
	parent, err := privateChild(anchor, ".mos-nodecontrol")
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
	fd := int(parent.Fd())
	if err := syscall.Mkdirat(fd, name, 0700); err != nil && err != syscall.EEXIST {
		return nil, err
	}
	child, err := syscall.Openat(fd, name, syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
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
