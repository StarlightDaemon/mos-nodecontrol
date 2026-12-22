package privatefile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Templates opens the fixed child below the private state directory.
// A link, a different mount, or a child open to another user is unsafe.
func Templates(state string) (*os.File, error) {
	root, err := Pin(state, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = unix.Mkdirat(int(root.Fd()), "templates", 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, ErrUnsafe
	}
	dir, err := child(root, "templates", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	if !trustedDir(dir, true) || root.Sync() != nil {
		dir.Close()
		return nil, ErrUnsafe
	}
	return dir, nil
}

var ErrDifferent = errors.New("an existing Compose file differs from this preparation. Check the original mapping before preparing again")

// Retain writes a private Compose template or permission file exactly once.
// Existing permissions may be read-only after activation. Never repair the
// file, open a special file for I/O, or include a private path in an error.
func Retain(dir *os.File, name string, data []byte) error {
	if !trustedDir(dir, true) || len(data) == 0 {
		return ErrUnsafe
	}
	old, err := child(dir, name, unix.O_PATH, 0)
	if err == nil {
		defer old.Close()
		return sameContents(dir, old, name, data)
	}
	if !errors.Is(err, unix.ENOENT) {
		return ErrUnsafe
	}
	fd := int(dir.Fd())
	tmp, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", fd), ".preparation-")
	if err != nil {
		return ErrUnsafe
	}
	defer tmp.Close()
	from := filepath.Base(tmp.Name())
	installed := false
	defer func() {
		if !installed {
			_ = unix.Unlinkat(fd, from, 0)
		}
	}()
	if _, err = tmp.Write(data); err != nil || tmp.Sync() != nil || !trustedDir(dir, true) {
		return ErrUnsafe
	}
	if err = unix.Renameat2(fd, from, fd, name, unix.RENAME_NOREPLACE); err != nil {
		return ErrUnsafe
	}
	installed = true
	if dir.Sync() != nil {
		return ErrUnsafe
	}
	return sameContents(dir, tmp, name, data)
}

func sameContents(dir, held *os.File, name string, data []byte) error {
	st, err := held.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode() != 0400 && st.Mode() != 0600 {
		return ErrUnsafe
	}
	u := st.Sys().(*syscall.Stat_t)
	if u.Uid != uint32(os.Geteuid()) || u.Nlink != 1 {
		return ErrUnsafe
	}
	if st.Size() != int64(len(data)) {
		return ErrDifferent
	}
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", held.Fd()))
	if err != nil {
		return ErrUnsafe
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, st.Size()+1))
	if err != nil {
		return ErrUnsafe
	}
	if !bytes.Equal(data, raw) {
		return ErrDifferent
	}
	current, err := child(dir, name, unix.O_PATH, 0)
	if err != nil {
		return ErrUnsafe
	}
	defer current.Close()
	after, err := current.Stat()
	if err != nil || !os.SameFile(st, after) || !trustedDir(dir, true) {
		return ErrUnsafe
	}
	a, b := st.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if a.Ctim != b.Ctim || a.Size != b.Size || a.Nlink != b.Nlink || a.Mode != b.Mode || a.Uid != b.Uid {
		return ErrUnsafe
	}
	return nil
}
