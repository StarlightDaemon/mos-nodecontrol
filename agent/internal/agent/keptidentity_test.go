package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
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
