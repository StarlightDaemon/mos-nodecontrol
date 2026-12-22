package mos

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// BindStorage stays local. The comparable value is for two observations
// during the same review, never for proving ownership or opening a file.
type BindStorage struct {
	protection Protection
	record     string
	objects    [32]bindObject
}
type bindObject struct {
	inode, mount uint64
	born         unix.StatxTimestamp
	uid, gid     uint32
	mode         uint16
}

func (BindStorage) String() string     { return "[local bind storage]" }
func (b BindStorage) GoString() string { return b.String() }
func (b BindStorage) Protection() Protection {
	if b.protection == DirectDevice || b.protection == ActiveLUKS2 {
		return b.protection
	}
	return UnknownProtection
}

// InspectBindStorage never reads a bind's contents. Only accept direct
// subdirectories on one mounted pool, without aliases or nested mounts.
func InspectBindStorage(ctx context.Context, table, pool string, paths []string) BindStorage {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return (layerProbe{kernelLayer, mappingStatus}).binds(ctx, table, pool, paths)
}

func (p layerProbe) binds(ctx context.Context, table, pool string, paths []string) BindStorage {
	var none BindStorage
	if ctx.Err() != nil || len(paths) == 0 || len(paths) > len(none.objects) || !filepath.IsAbs(pool) || filepath.Clean(pool) != pool || pool == "/" {
		return none
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, pool, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return none
	}
	root := os.NewFile(uintptr(fd), "bind pool")
	defer root.Close()
	record, err := PinnedPoolRecord(table, pool, root)
	m, ok := directoryRecord(record)
	if err != nil || !ok {
		return none
	}
	out := BindStorage{record: record}
	rels := make([]string, len(paths))
	for i, path := range paths {
		rel, err := filepath.Rel(pool, path)
		if err != nil || !filepath.IsLocal(rel) || filepath.Clean(path) != path || !strings.Contains(rel, "/") || strings.HasPrefix(rel, ".mos-nodecontrol/") {
			return none
		}
		for _, other := range rels[:i] {
			if overlapsTree(rel, other) {
				return none
			}
		}
		rels[i] = rel
		obj, ok := bindIdentity(fd, rel)
		if !ok {
			return none
		}
		out.objects[i] = obj
	}
	check := func() bool { return ctx.Err() == nil && isolatedBinds(table, m, rels) }
	if !check() {
		return none
	}
	out.protection = p.pinned(ctx, table, pool, "", root)
	if out.Protection() == UnknownProtection || !check() {
		return none
	}
	for i, rel := range rels {
		obj, ok := bindIdentity(fd, rel)
		if !ok || obj != out.objects[i] {
			return none
		}
	}
	if last, e := PinnedPoolRecord(table, pool, root); e != nil || last != record || ctx.Err() != nil {
		return none
	}
	return out
}

func overlapsTree(a, b string) bool {
	return a == b || a == "/" || b == "/" || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func isolatedBinds(table string, m mountedDirectory, rels []string) bool {
	// Reject mounts inside a bind even on an entirely different device.
	reject := func(target string) bool {
		if !filepath.IsAbs(target) || filepath.Clean(target) != target || strings.ContainsRune(target, 0) {
			return true
		}
		if strings.HasPrefix(target, m.target+"/") {
			for _, rel := range rels {
				if overlapsTree(strings.TrimPrefix(target, m.target+"/"), rel) {
					return true
				}
			}
		}
		return false
	}
	devs, err := deviceMounts(table, reject, m.device)
	if err != nil || devs[m.device][m.target] != "/" {
		return false
	}
	// A second view of the same subtree could hide another consumer
	// behind an unrelated string in the Docker inventory.
	for target, source := range devs[m.device] {
		if target == m.target {
			continue
		}
		for _, rel := range rels {
			if overlapsTree(source, "/"+rel) {
				return false
			}
		}
	}
	return true
}

func bindIdentity(root int, rel string) (bindObject, bool) {
	fd, err := unix.Openat2(root, rel, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return bindObject{}, false
	}
	defer unix.Close(fd)
	var st unix.Statx_t
	const mask = unix.STATX_INO | unix.STATX_BTIME | unix.STATX_MNT_ID | unix.STATX_UID | unix.STATX_GID | unix.STATX_MODE
	if unix.Statx(fd, "", unix.AT_EMPTY_PATH, mask, &st) != nil || st.Mask&mask != mask || st.Ino == 0 || st.Mnt_id == 0 {
		return bindObject{}, false
	}
	return bindObject{st.Ino, st.Mnt_id, st.Btime, st.Uid, st.Gid, st.Mode}, true
}
