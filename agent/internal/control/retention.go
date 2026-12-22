package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"golang.org/x/sys/unix"
)

// Verify the actual destination profile (its name can differ after a rename),
// activation receipt and a fresh MOS running-state observation.
func (s *Service) verifyActivation(ctx context.Context, actor string, grant migration.Grant) error {
	if grant.Source != actor || grant.Destination != s.NodeID() || !id(grant.Workload) {
		return migration.ErrAuthority
	}
	a, err := s.adapter(ctx, grant.Workload, actor)
	if err != nil {
		return err
	}
	defer a.dir.Close()
	phase, _, prior, err := s.ledger().Status(grant.Workload)
	if err != nil {
		return err
	}
	if phase != "owner" || prior != grant {
		return migration.ErrAuthority
	}
	if err := a.checkProtection(grant); err != nil {
		return err
	}
	receipt, err := os.ReadFile(filepath.Join(a.dir.Path(), stageKey(grant)+".activated"))
	if err != nil || string(receipt) != grant.Digest {
		return errors.New("destination activation receipt unavailable")
	}
	snapshot := s.Federation.Inventory.Read(ctx)
	if snapshot.Status == "ok" {
		for _, w := range snapshot.Items {
			if w.Kind == a.p.Kind && w.Name == a.p.Name && strings.EqualFold(w.State, "running") {
				current, _, latest, err := s.ledger().Status(grant.Workload)
				if err != nil {
					return err
				}
				if current != "owner" || latest != grant {
					return migration.ErrAuthority
				}
				return a.checkProtection(grant)
			}
		}
	}
	return errors.New("MOS has not confirmed the transferred workload is running")
}

func (s *Service) removeRetained(ctx context.Context, q Command) error {
	ledger := s.ledger()
	phase, _, g, err := ledger.Status(q.Workload)
	if err != nil {
		return err
	}
	if !migration.TransferComplete(phase) || g.Source != s.NodeID() || g.Transaction != q.Transaction {
		return migration.ErrAuthority
	}
	if phase == "cleaned" {
		return nil
	}
	var active bool
	if err := s.rpc(ctx, g.Destination, "verify-activation", g, &active); err != nil {
		return err
	}
	if !active {
		return errors.New("the destination did not confirm that it runs this workload, so no retained data was deleted. Check that the workload runs on the destination, then choose Permanently delete retained source data again")
	}
	a, err := s.adapter(ctx, q.Workload, g.Destination)
	if err != nil {
		return err
	}
	defer a.dir.Close()
	stage, err := os.Open(a.dir.Path())
	if err != nil {
		return err
	}
	defer stage.Close()
	key := stageKey(g)
	payload := ".data"
	if a.p.Kind == "compose" {
		payload = ".bundle"
	}
	return ledger.RemoveRetained(g, func() error {
		if err := s.writeAuthority(ctx, g.Destination); err != nil {
			return err
		}
		if err := s.checkStorage(ctx, a.p); err != nil {
			return err
		}
		pool := s.storagePath(a.p.Storage)
		if !a.dir.Mounted() || !mos.MatchesMount(s.Config.MountInfoPath, pool, stage) {
			return fmt.Errorf("the pool that holds MOS NodeControl's transfer folder (%s) is not mounted, or is not the one this step opened, so no retained data was deleted. When it is mounted again, choose Permanently delete retained source data again", pool)
		}
		// MOS's snapshots of an LXC container were kept with the retained
		// data at the fence (OL-070, D-086); they go with it.
		for _, name := range []string{key + payload, key + ".archive", key + ".snaps"} {
			if err := removeEntry(ctx, int(stage.Fd()), name); err != nil {
				return errors.New("retained data removal interrupted; verify the pool and nested mounts before retrying")
			}
		}
		return stage.Sync()
	})
}

// Each recursive step is relative to a pinned directory. NO_XDEV rejects
// bind mounts too. O_PATH opens a final symlink itself without dereferencing it.
func removeEntry(ctx context.Context, parent int, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.Unlinkat(parent, name, 0)
	}
	readFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(readFD), "retained-directory")
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(128)
		for _, child := range names {
			if e := removeEntry(ctx, readFD, child); e != nil {
				return e
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	return unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
}
