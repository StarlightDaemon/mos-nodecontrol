package control

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// OL-062: the authority ledger's folder is not created in place of a
// plugin folder that was renamed away from the state pool.
func TestLedgerFolderNotCreatedWhenStateFolderMissing(t *testing.T) {
	cfg := config.Defaults()
	cfg.PoolsRoot = testutil.TempDir(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	cfg.StateDir = filepath.Join(pool, ".mos-nodecontrol")
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &Service{Config: cfg, NodeID: func() string { return "node-a" }}

	if err := s.ensureLedgerDir(); err != nil {
		t.Fatalf("before the pool is kept: %v", err)
	}
	mos.KeepPrivateFolder(pool)
	if err := s.ensureLedgerDir(); err != nil {
		t.Fatalf("kept pool with its folder: %v", err)
	}
	if err := os.Rename(cfg.StateDir, filepath.Join(pool, "aside")); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureLedgerDir(); !errors.Is(err, mos.ErrPrivateFolderMissing) {
		t.Fatalf("got %v, want ErrPrivateFolderMissing", err)
	}
	if _, err := os.Lstat(cfg.StateDir); !os.IsNotExist(err) {
		t.Fatalf("the ledger recreated the plugin's folder (%v)", err)
	}
}
