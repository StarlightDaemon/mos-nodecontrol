package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const maxIdentityFile = 4096

// Follow no links, including in parent components. The configured pool
// itself may be a separate mount. Its children must remain on that mount.
func openDirectory(path string, create bool) (*os.File, error) {
	if path == "" {
		return nil, ErrCorrupt
	}
	path = filepath.Clean(path)
	flags := uint64(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_NONBLOCK)
	how := unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_SYMLINKS}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &how)
	if errors.Is(err, unix.ENOENT) && create {
		parent := filepath.Dir(path)
		if parent == path {
			return nil, ErrCorrupt
		}
		up, err := openDirectory(parent, true)
		if err != nil {
			return nil, err
		}
		defer up.Close()
		name := filepath.Base(path)
		if !filepath.IsLocal(name) || name == "." {
			return nil, ErrCorrupt
		}
		if err := unix.Mkdirat(int(up.Fd()), name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
		how.Resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
		fd, err = unix.Openat2(int(up.Fd()), name, &how)
		if err != nil {
			return nil, ErrCorrupt
		}
		return os.NewFile(uintptr(fd), path), nil
	}
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return nil, ErrCorrupt
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func owned(st fs.FileInfo) bool {
	return st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func privateDir(dir *os.File) bool {
	st, err := dir.Stat()
	return err == nil && st.IsDir() && owned(st) && st.Mode().Perm()&0077 == 0
}

func stillHere(dir *os.File) bool {
	current, err := openDirectory(dir.Name(), false)
	if err != nil {
		return false
	}
	defer current.Close()
	a, err := dir.Stat()
	b, other := current.Stat()
	return err == nil && other == nil && os.SameFile(a, b) && privateDir(dir)
}

func openStore(path string, create bool) (*os.File, error) {
	dir, err := openDirectory(path, create)
	if err != nil {
		return nil, err
	}
	if !privateDir(dir) || !stillHere(dir) {
		dir.Close()
		return nil, fmt.Errorf("%w: a private owned identity directory is required", ErrCorrupt)
	}
	return dir, nil
}

func regular(st fs.FileInfo) bool {
	return st.Mode().IsRegular() && st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 &&
		owned(st) && st.Sys().(*syscall.Stat_t).Nlink == 1 && st.Mode().Perm()&^0644 == 0 &&
		st.Mode().Perm()&0400 != 0 && st.Size() >= 0 && st.Size() <= maxIdentityFile
}

// Inspect an inert descriptor first. Even a FIFO or device in place of
// an identity file must never be opened for data.
func inspect(dir *os.File, name string) (*os.File, fs.FileInfo, error) {
	if name != RecordFile && name != KeyFile && name != pendingRecord {
		return nil, nil, ErrCorrupt
	}
	fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV | unix.RESOLVE_BENEATH,
	})
	if errors.Is(err, unix.ENOENT) {
		return nil, nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, nil, ErrCorrupt
	}
	f := os.NewFile(uintptr(fd), name)
	st, err := f.Stat()
	if err != nil || !regular(st) {
		f.Close()
		return nil, nil, ErrCorrupt
	}
	return f, st, nil
}

func same(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() &&
		a.Sys().(*syscall.Stat_t).Ctim == b.Sys().(*syscall.Stat_t).Ctim
}

type entry struct {
	file *os.File
	info fs.FileInfo
	data []byte
}

func (e *entry) close() {
	clear(e.data)
	_ = e.file.Close()
}

func (e *entry) current(dir *os.File) bool {
	now, st, err := inspect(dir, e.info.Name())
	if err != nil {
		return false
	}
	defer now.Close()
	return same(e.info, st)
}

func readEntry(dir *os.File, name string, repair bool) (*entry, error) {
	pin, st, err := inspect(dir, name)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	if name == KeyFile && !repair && st.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%w: identity key permissions are too broad for enrollment", ErrCorrupt)
	}
	// Open only the pinned regular file, even if the name changes.
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", pin.Fd()), os.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrCorrupt
	}
	data, err := io.ReadAll(io.LimitReader(f, maxIdentityFile+1))
	e := &entry{f, st, data}
	if err != nil || int64(len(data)) != st.Size() || !e.current(dir) {
		e.close()
		return nil, ErrCorrupt
	}
	return e, nil
}

// Correct only an already matched key, without looking it up by name.
func (e *entry) restrict(dir *os.File) error {
	if !e.current(dir) || !stillHere(dir) {
		return ErrCorrupt
	}
	if e.info.Mode().Perm()&0077 == 0 {
		return nil
	}
	// A read-only owner must not gain write access during a repair.
	mode := e.info.Mode().Perm() & 0600
	if e.file.Chmod(mode) != nil || e.file.Sync() != nil {
		return ErrCorrupt
	}
	now, err := e.file.Stat()
	if err != nil || !regular(now) || now.Mode().Perm() != mode || !os.SameFile(e.info, now) {
		return ErrCorrupt
	}
	// f.Stat on a proc descriptor has a numeric name. Recheck the
	// original directory entry after changing the mode.
	check, st, err := inspect(dir, e.info.Name())
	if err != nil {
		return ErrCorrupt
	}
	defer check.Close()
	if !same(now, st) {
		return ErrCorrupt
	}
	e.info = st
	return nil
}
