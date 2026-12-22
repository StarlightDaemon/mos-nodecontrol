package mos

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// DirectoryPlacement is local evidence. Do not send the native path,
// mount record, inode or device number to a peer.
type DirectoryPlacement struct {
	Relative string
	Inode    uint64
	Device   string
	Mount    string
}

var ErrDirectoryPlacement = errors.New("the native workload folder must be on the selected writable ext4 pool")

type mountedDirectory struct {
	record, target, root, device string
}

func directoryRecord(line string) (mountedDirectory, bool) {
	prefix, suffix, ok := strings.Cut(line, " - ")
	a, b := MountInfoFields(prefix), MountInfoFields(suffix)
	if !ok || len(a) < 6 || len(b) < 3 || b[0] != "ext4" || !slices.Contains(strings.Split(a[5], ","), "rw") ||
		!slices.Contains(strings.Split(b[2], ","), "rw") {
		return mountedDirectory{}, false
	}
	target, root := unescape(a[4]), unescape(a[3])
	if !filepath.IsAbs(target) || filepath.Clean(target) != target || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return mountedDirectory{}, false
	}
	return mountedDirectory{line, target, root, a[2]}, true
}

// Map the mount root and the path inside that mount. This works for
// the bind-mounted LXC directory as well as for a direct folder.
func (m mountedDirectory) relativeTo(pool mountedDirectory, native string) string {
	if pool.root != "/" || m.device != pool.device {
		return ""
	}
	rel, err := filepath.Rel(m.target, native)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return ""
	}
	rel = strings.TrimPrefix(filepath.Join(m.root, rel), "/")
	if rel == "" || rel == ".mos-nodecontrol" || strings.HasPrefix(rel, ".mos-nodecontrol/") {
		return ""
	}
	return rel
}

func visibleDirectory(mountInfoPath, id, path string) (mountedDirectory, bool) {
	f, err := os.Open(mountInfoPath)
	if err != nil {
		return mountedDirectory{}, false
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scan.Scan() {
		if !strings.HasPrefix(scan.Text(), id+" ") {
			continue
		}
		m, ok := directoryRecord(scan.Text())
		if ok && (m.target == path || strings.HasPrefix(path, strings.TrimSuffix(m.target, "/")+"/")) {
			return m, true
		}
	}
	return mountedDirectory{}, false
}

// PinnedPoolRecord is for local bindings only. Require the held descriptor
// to be the root of the selected writable ext4 mount. The record changes
// after a remount and can contain local device and path details.
func PinnedPoolRecord(mountInfoPath, pool string, held *os.File) (string, error) {
	if held == nil || !filepath.IsAbs(pool) || pool == "/" || filepath.Clean(pool) != pool {
		return "", ErrDirectoryPlacement
	}
	id := descriptorMountID(held)
	m, ok := visibleDirectory(mountInfoPath, id, pool)
	if id == "" || !ok || m.target != pool || m.root != "/" {
		return "", ErrDirectoryPlacement
	}
	f, err := unix.Openat2(unix.AT_FDCWD, pool, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return "", ErrDirectoryPlacement
	}
	now := os.NewFile(uintptr(f), "selected mount")
	defer now.Close()
	current, err := now.Stat()
	if err != nil {
		return "", ErrDirectoryPlacement
	}
	prior, err := held.Stat()
	if err != nil || !os.SameFile(current, prior) || descriptorMountID(now) != id {
		return "", ErrDirectoryPlacement
	}
	return m.record, nil
}

// InspectDirectory checks the open directories, including paths reached
// through a bind mount. A matching string or device number is insufficient.
func InspectDirectory(mountInfoPath, pool, native string) (DirectoryPlacement, error) {
	var result DirectoryPlacement
	if !filepath.IsAbs(pool) || pool == "/" || !filepath.IsAbs(native) {
		return result, ErrDirectoryPlacement
	}
	canonical, err := filepath.EvalSymlinks(pool)
	if err != nil || canonical != pool {
		return result, ErrDirectoryPlacement
	}
	path, err := filepath.EvalSymlinks(native)
	if err != nil {
		return result, ErrDirectoryPlacement
	}
	const flags = os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW
	root, err := os.OpenFile(pool, flags, 0)
	if err != nil {
		return result, ErrDirectoryPlacement
	}
	defer root.Close()
	folder, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return result, ErrDirectoryPlacement
	}
	defer folder.Close()
	rootID, folderID := descriptorMountID(root), descriptorMountID(folder)
	if rootID == "" || folderID == "" {
		return result, ErrDirectoryPlacement
	}
	pm, ok := visibleDirectory(mountInfoPath, rootID, pool)
	if !ok || pm.target != pool {
		return result, ErrDirectoryPlacement
	}
	fm, ok := visibleDirectory(mountInfoPath, folderID, path)
	if !ok {
		return result, ErrDirectoryPlacement
	}
	rel := fm.relativeTo(pm, path)
	if rel == "" {
		return result, ErrDirectoryPlacement
	}
	// Resolve beneath the pinned mount. No submount or symlink may
	// turn the directory returned to a profile into another location.
	checked, err := unix.Openat2(int(root.Fd()), rel, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return result, ErrDirectoryPlacement
	}
	held := os.NewFile(uintptr(checked), "checked-native")
	defer held.Close()
	actual, err := folder.Stat()
	expected, other := held.Stat()
	if err != nil || other != nil || !os.SameFile(actual, expected) || !MatchesMount(mountInfoPath, pool, root) {
		return result, ErrDirectoryPlacement
	}
	return DirectoryPlacement{Relative: rel, Inode: actual.Sys().(*syscall.Stat_t).Ino, Device: pm.device, Mount: pm.record + "\x00" + fm.record}, nil
}

// MountedUUID checks the OS block-device aliases against the actual
// mounted device. Never read device data or invoke a filesystem utility.
func MountedUUID(device string) string {
	return blockUUID("/dev/disk/by-uuid", device, func(path string) (string, bool) {
		var st unix.Stat_t
		if unix.Stat(path, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFBLK {
			return "", false
		}
		return fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)), true
	})
}

func blockUUID(dir, device string, identify func(string) (string, bool)) string {
	entries, err := os.ReadDir(dir)
	if err != nil || device == "" || len(entries) > 4096 {
		return ""
	}
	found := ""
	for _, entry := range entries {
		key, err := uuid.Parse(entry.Name())
		if err != nil || key == uuid.Nil || key.String() != strings.ToLower(entry.Name()) {
			continue
		}
		v, ok := identify(filepath.Join(dir, entry.Name()))
		if !ok || v != device {
			continue
		}
		if found != "" {
			return ""
		}
		found = key.String()
	}
	return found
}
