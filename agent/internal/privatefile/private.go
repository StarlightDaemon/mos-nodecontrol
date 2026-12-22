// Package privatefile protects the plugin's database, logs and transfers.
// A verified parent directory and a private file are separate checks.
package privatefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var ErrUnsafe = errors.New("the plugin storage path, ownership or permissions could not be verified")

// PinState requires a private directory without links in any component.
func PinState(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrUnsafe
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NONBLOCK,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, ErrUnsafe
	}
	f := os.NewFile(uintptr(fd), path)
	if !trustedDir(f, true) {
		f.Close()
		return nil, ErrUnsafe
	}
	return f, nil
}

// Pin keeps a trusted directory open. A fallback log directory may be
// searchable by others, but must never be writable by them.
func Pin(path string, private bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	if !trustedDir(f, private) {
		f.Close()
		return nil, ErrUnsafe
	}
	return f, nil
}

func trustedDir(f *os.File, private bool) bool {
	if f == nil {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.IsDir() && st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) &&
		st.Mode().Perm()&0022 == 0 && (!private || st.Mode().Perm()&0077 == 0)
}

func child(dir *os.File, name string, flags, mode uint64) (*os.File, error) {
	if dir == nil || !filepath.IsLocal(name) || name != filepath.Base(name) || name == "." {
		return nil, ErrUnsafe
	}
	fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
		Flags:   flags | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Mode:    mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func valid(st os.FileInfo) bool {
	if st == nil || !st.Mode().IsRegular() || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	raw := st.Sys().(*syscall.Stat_t)
	// Previous versions could create 0644 databases and 0640 logs.
	// Never widen access or adopt a file another user could write to.
	return raw.Uid == uint32(os.Geteuid()) && raw.Nlink == 1 && st.Mode().Perm()&^0044 == 0600
}

// Inspect returns nil,nil for a missing entry. O_PATH does not open the
// contents of a device, pipe or database and avoids releasing SQLite's
// process-scoped record locks by closing a second data descriptor.
func Inspect(dir *os.File, name string, tighten bool) (os.FileInfo, error) {
	f, err := child(dir, name, unix.O_PATH, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrUnsafe
	}
	defer f.Close()
	return inspectHandle(f, tighten)
}

func inspectHandle(f *os.File, tighten bool) (os.FileInfo, error) {
	st, err := f.Stat()
	if err != nil || !valid(st) {
		return nil, ErrUnsafe
	}
	if st.Mode().Perm() != 0600 {
		// Change the pinned object, never a fresh lookup of its name.
		if !tighten || os.Chmod(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), 0600) != nil {
			return nil, ErrUnsafe
		}
		st, err = f.Stat()
		if err != nil || !valid(st) || st.Mode().Perm() != 0600 {
			return nil, ErrUnsafe
		}
	}
	return st, nil
}

// OpenTransfer never opens an existing device, follows a replacement or
// repairs permissions. Only an incoming transfer may create a new file.
// A reader shares its lock with other readers. A receiver owns its prefix.
func OpenTransfer(dir *os.File, name string, incoming bool) (*os.File, error) {
	if !trustedDir(dir, true) {
		return nil, ErrUnsafe
	}
	pin, err := child(dir, name, unix.O_PATH, 0)
	var f *os.File
	if incoming && errors.Is(err, unix.ENOENT) {
		f, err = child(dir, name, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CREAT|unix.O_EXCL, 0600)
	} else if err == nil {
		defer pin.Close()
		if _, err = inspectHandle(pin, false); err != nil {
			return nil, ErrUnsafe
		}
		flags := unix.O_RDONLY
		if incoming {
			flags = unix.O_RDWR
		}
		f, err = os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", pin.Fd()), flags|unix.O_NONBLOCK, 0)
	}
	if err != nil {
		return nil, ErrUnsafe
	}
	lock := unix.LOCK_SH
	if incoming {
		lock = unix.LOCK_EX
	}
	if unix.Flock(int(f.Fd()), lock|unix.LOCK_NB) != nil {
		f.Close()
		return nil, ErrUnsafe
	}
	if _, err := CheckTransfer(dir, name, f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// CheckTransfer requires the private file still named by the pinned parent.
func CheckTransfer(dir *os.File, name string, f *os.File) (os.FileInfo, error) {
	if !trustedDir(dir, true) {
		return nil, ErrUnsafe
	}
	current, err := Inspect(dir, name, false)
	if err != nil || current == nil || f == nil {
		return nil, ErrUnsafe
	}
	st, err := inspectHandle(f, false)
	if err != nil || !os.SameFile(st, current) {
		return nil, ErrUnsafe
	}
	return st, nil
}

// Append opens the previously inspected file, or creates a new private
// file exclusively. A replaced or redirected name receives no bytes.
func Append(dir *os.File, name string, previous os.FileInfo) (*os.File, error) {
	flags := uint64(unix.O_WRONLY | unix.O_APPEND | unix.O_NONBLOCK)
	mode := uint64(0)
	if previous == nil {
		flags |= unix.O_CREAT | unix.O_EXCL
		mode = 0600
	}
	f, err := child(dir, name, flags, mode)
	if err != nil {
		return nil, ErrUnsafe
	}
	st, err := f.Stat()
	if err != nil || !valid(st) || st.Mode().Perm() != 0600 || (previous != nil && !os.SameFile(previous, st)) {
		f.Close()
		return nil, ErrUnsafe
	}
	return f, nil
}
