package dockercheck

import (
	"context"
	"io"
	"os"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

// Only the standard overlay2 layout can provide this observation.
// The agent never mounts a layer, opens a file inside it, follows a link,
// reads a file's contents or asks Docker for a filesystem export.
type overlayStore struct {
	root, marker string
	uid, gid     uint32
}
type overlayPaths struct{ Upper, Lower string }

func (overlayPaths) String() string     { return "[private Docker layers]" }
func (l overlayPaths) GoString() string { return l.String() }

// Require the matching init layer first. An unexpected, repeated or
// unsupported lower layer cannot establish what a bind mount hides.
func (s overlayStore) layerNames(p *overlayPaths) []string {
	if p == nil || len(p.Lower) > 16384 {
		return nil
	}
	lower := strings.Split(p.Lower, ":")
	if len(lower) < 2 || len(lower) > 128 {
		return nil
	}
	paths := append([]string{p.Upper}, lower...)
	names := make([]string, len(paths))
	seen := make(map[string]bool, len(paths))
	for i, path := range paths {
		part, baseOK := strings.CutPrefix(path, s.root+"/overlay2/")
		id, suffixOK := strings.CutSuffix(part, "/diff")
		if !baseOK || !suffixOK || seen[id] {
			return nil
		}
		if i == 1 {
			if id != names[0]+"-init" {
				return nil
			}
		} else if !fullID.MatchString(id) {
			return nil
		}
		seen[id] = true
		names[i] = id
	}
	return names
}

type layerIdentity struct {
	mount, inode     uint64
	created, changed unix.StatxTimestamp
	mode             uint16
	links            uint32
	diffParent       bool
}

// Docker can create and remove the merged directory while listing
// changes. Only the upper and its matching init parent can change
// their ctime across that call.
// Require the same object, permissions, link count and absence of a
// merged directory on either side. Recheck all timestamps afterward.
func sameAcrossDiff(before, after []layerIdentity) bool {
	if len(before) == 0 || len(before) != len(after) {
		return false
	}
	for i, a := range before {
		b := after[i]
		if a.diffParent && b.diffParent {
			a.changed = b.changed
		}
		if a != b {
			return false
		}
	}
	return true
}

func (s overlayStore) directory(parent int, name string) (*os.File, layerIdentity) {
	resolve := uint64(unix.RESOLVE_NO_SYMLINKS)
	if parent != unix.AT_FDCWD {
		resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	}
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_NOATIME | unix.O_NONBLOCK,
		Resolve: resolve,
	})
	if err != nil {
		return nil, layerIdentity{}
	}
	var st unix.Statx_t
	const fields = unix.STATX_MNT_ID | unix.STATX_INO | unix.STATX_CTIME | unix.STATX_BTIME | unix.STATX_MODE | unix.STATX_UID | unix.STATX_GID | unix.STATX_NLINK
	if unix.Statx(fd, "", unix.AT_EMPTY_PATH, fields, &st) != nil || st.Mask&fields != fields || st.Mnt_id == 0 || st.Ino == 0 ||
		st.Btime.Sec <= 0 || st.Nlink == 0 || st.Uid != s.uid || st.Gid != s.gid || st.Mode&0022 != 0 {
		unix.Close(fd)
		return nil, layerIdentity{}
	}
	return os.NewFile(uintptr(fd), "Docker layer directory"), layerIdentity{
		mount: st.Mnt_id, inode: st.Ino, created: st.Btime, changed: st.Ctime,
		mode: st.Mode & 07777, links: st.Nlink,
	}
}

// Require positive evidence that trusted attributes are visible. An
// unprivileged list can silently omit them. Permit only the filesystem
// UUID on the upper root, with no attributes on the mount directories.
// Check the size without ever retrieving the identifier.
func plainDirectory(f *os.File, count int, marker string) bool {
	fd := int(f.Fd())
	var names [128]byte
	n, err := unix.Flistxattr(fd, names[:])
	if err != nil || n < 0 || n > len(names) {
		return false
	}
	if count > 0 {
		if marker == "" || string(names[:n]) != marker+"\x00" {
			return false
		}
		if size, err := unix.Fgetxattr(fd, marker, nil); err != nil || size != 16 {
			return false
		}
	} else if n != 0 {
		return false
	}
	// Read at most the expected number of names plus one.
	entries, err := f.Readdirnames(count + 1)
	return len(entries) == count && (err == nil || err == io.EOF)
}

var simpleDestination = regexp.MustCompile(`^/[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func (s overlayStore) emptyMounts(ctx context.Context, c running, diff string) []layerIdentity {
	if ctx.Err() != nil || len(c.Mounts) == 0 || len(c.Mounts) > 8 || !onlyMountAdditions(diff, c.Mounts) ||
		strings.Count(diff, "\n")+1 != len(c.Mounts) {
		return nil
	}
	for _, m := range c.Mounts {
		if m.Type != "bind" || !simpleDestination.MatchString(m.Destination) {
			return nil
		}
	}
	names := s.layerNames(c.Layers)
	if len(names) == 0 {
		return nil
	}
	root, baseID := s.directory(unix.AT_FDCWD, s.root)
	if root == nil {
		return nil
	}
	defer root.Close()
	store, storeID := s.directory(int(root.Fd()), "overlay2")
	if store == nil {
		return nil
	}
	defer store.Close()
	evidence := []layerIdentity{baseID, storeID}
	for i, name := range names {
		if ctx.Err() != nil {
			return nil
		}
		entries := s.checkLayer(store, name, c.Mounts, i)
		if len(entries) == 0 {
			return nil
		}
		evidence = append(evidence, entries...)
	}
	return evidence
}

func (s overlayStore) checkLayer(store *os.File, name string, mounts []mount, position int) []layerIdentity {
	upper := position == 0
	layer, id := s.directory(int(store.Fd()), name)
	if layer == nil {
		return nil
	}
	defer layer.Close()
	// layerNames requires the upper directory followed by the init
	// layer with the same ID. No image parent gets this exception.
	if upper || position == 1 {
		var st unix.Stat_t
		if unix.Fstatat(int(layer.Fd()), "merged", &st, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT) != unix.ENOENT {
			return nil
		}
		id.diffParent = true
	}
	diff, root := s.directory(int(layer.Fd()), "diff")
	if diff == nil {
		return nil
	}
	defer diff.Close()
	evidence := []layerIdentity{id, root}
	if upper && !plainDirectory(diff, len(mounts), s.marker) {
		return nil
	}
	for _, m := range mounts {
		leaf := m.Destination[1:]
		fd := int(diff.Fd())
		if !upper {
			// Every reported lower must lack the name, even a whiteout,
			// symbolic link or empty directory. Require explicit absence.
			var st unix.Stat_t
			if unix.Fstatat(fd, leaf, &st, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT) != unix.ENOENT {
				return nil
			}
			continue
		}
		child, stamp := s.directory(fd, leaf)
		if child == nil {
			return nil
		}
		clean := stamp.mode == 0755 && plainDirectory(child, 0, "")
		child.Close()
		if !clean {
			return nil
		}
		evidence = append(evidence, stamp)
	}
	return evidence
}
