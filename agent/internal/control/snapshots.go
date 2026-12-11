package control

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// MOS keeps an LXC container's snapshots in <container folder>/snaps/<name>/
// (config, rootfs, ts). A snapshot taken before the first preparation has no
// start check in its config. When the container moves away, runtime.py moves
// snaps/ into the retained data at the fence, where nothing can start it,
// and removing the retained data deletes it (OL-070, D-086). The plan and
// the move check only count them here, to say so.

// snapshotsNotAFolder is what snapshotCount returns when snaps is a link or
// not a folder; preparation and the move refuse that.
const snapshotsNotAFolder = -1

// snapshotCount counts the folders in <folder>/snaps without following a
// link at either step. 0 when there is no snaps folder.
func snapshotCount(folder string) (int, error) {
	dir, err := unix.Open(folder, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, "snaps", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return 0, nil
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return snapshotsNotAFolder, nil
	case err != nil:
		return 0, err
	}
	f := os.NewFile(uintptr(fd), "snaps")
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		var st unix.Stat_t
		if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR {
			n++
		}
	}
	return n, nil
}

// snapshotWords says how many snapshots there are, for the plan and the
// move check.
func snapshotWords(n int) string {
	if n == 1 {
		return "1 MOS snapshot"
	}
	return fmt.Sprintf("%d MOS snapshots", n)
}

// snapshotTie is the plan's line for a container's snapshots, or false.
func snapshotTie(folder string) (Tie, bool) {
	n, err := snapshotCount(folder)
	switch {
	case err != nil:
		return Tie{"setting", "the container's snapshot folder could not be read", "check the container's folder on this server, then plan again", true}, true
	case n == snapshotsNotAFolder:
		return Tie{"setting", "a snaps entry in the container's folder that is a link or not a folder",
			"remove it, or make it MOS's snapshot folder; preparation and the move refuse it", true}, true
	case n == 0:
		return Tie{}, false
	}
	return Tie{"setting", snapshotWords(n) + " of the container, kept in its folder on this server",
		"they do not move with the container. At the move they are kept with this server's retained data, where nothing can start them; " +
			"Permanently delete retained source data (Moves) deletes them with it", false}, true
}
