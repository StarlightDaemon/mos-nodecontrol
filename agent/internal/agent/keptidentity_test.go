package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/logging"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// OL-062: when the boot device records this server's identity on a pool and
// the plugin's folder there was renamed away, the agent refuses with a
// message that says how to recover, and it never creates fresh state there.
func TestRenamedStateFolderIsNotReplaced(t *testing.T) {
	cfg := testConfig(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+"40 28 0:40 / "+pool+" rw - ext4 tank rw\n")
	cfg.StateDir = filepath.Join(pool, ".mos-nodecontrol")

	// First start: the identity is created on the pool.
	id, created, err := tryIdentity(cfg)
	if err != nil || !created {
		t.Fatalf("first start: created=%v err=%v", created, err)
	}

	// The location record now names this server.
	cfg.ExpectedNodeID = id.NodeID
	if again, _, err := tryIdentity(cfg); err != nil || again.NodeID != id.NodeID {
		t.Fatalf("restart with the folder in place: %v", err)
	}

	// The folder is renamed away.
	if err := os.Rename(cfg.StateDir, filepath.Join(pool, "aside")); err != nil {
		t.Fatal(err)
	}
	_, _, err = tryIdentity(cfg)
	if !errors.Is(err, errPermanent) {
		t.Fatalf("got %v, want a permanent refusal", err)
	}
	for _, want := range []string{cfg.StateDir, config.RecoveryPath, "put it back", "new ID"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message %q does not mention %q", err, want)
		}
	}
	if _, err := os.Lstat(cfg.StateDir); !os.IsNotExist(err) {
		t.Fatalf("a fresh state folder was created (%v)", err)
	}
	if _, err := identity.Existing(cfg.StateDir); err == nil {
		t.Fatal("an identity appeared in the renamed folder's place")
	}
	// The pool now keeps its folder for every other user of it.
	if err := mos.CheckPrivateFolder(pool); !errors.Is(err, mos.ErrPrivateFolderMissing) {
		t.Fatalf("pool not kept after the refusal: %v", err)
	}

	// Putting it back is all it takes.
	if err := os.Rename(filepath.Join(pool, "aside"), cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if again, _, err := tryIdentity(cfg); err != nil || again.NodeID != id.NodeID {
		t.Fatalf("after putting the folder back: %v", err)
	}
}

// The agent itself, started with the plugin folder renamed away: neither its
// log nor its task store creates a fresh folder in its place before the
// identity check refuses, so putting the folder back still works (candidate
// review M-05).
func TestStartWithTheStateFolderRenamed(t *testing.T) {
	cfg := testConfig(t)
	pool := filepath.Join(cfg.PoolsRoot, "vault")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	// The pool's real mount ID, so the log and the task store accept the
	// pool as mounted and would create their folders there.
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+mountID(t, pool)+" 28 0:41 / "+pool+" rw - ext4 vault rw\n")
	cfg.StateDir = filepath.Join(pool, ".mos-nodecontrol")
	cfg.LogPool = "vault"
	// Before the rename the log does go to the pool (asked directly: a
	// started agent would mark the pool kept for the whole test process).
	d := logging.NewDestination(cfg, 0)
	if path, warning := d.Select(false); warning != "" || !strings.HasPrefix(path, pool+"/") {
		t.Fatalf("the log did not go to the pool, so this test proves nothing: %s %s", path, warning)
	}
	d.Close()
	id, _, err := tryIdentity(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExpectedNodeID = id.NodeID
	if err := os.Rename(cfg.StateDir, filepath.Join(pool, "aside")); err != nil {
		t.Fatal(err)
	}
	start(t, cfg, Options{InitialBackoff: 10 * time.Millisecond})
	waitFor(t, "the identity refusal", func() bool {
		rep, err := query(t, cfg)
		return err == nil && strings.Contains(rep.Identity.Error, "put it back")
	})
	if _, err := os.Lstat(cfg.StateDir); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(cfg.StateDir)
		t.Fatalf("a fresh plugin folder was created at start (%v): %v", err, entries)
	}
}

// mountID is the mount ID the kernel gives the folder dir.
func mountID(t *testing.T, dir string) string {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "mnt_id:" {
			return fields[1]
		}
	}
	t.Fatal("no mount ID")
	return ""
}
