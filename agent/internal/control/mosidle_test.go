package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A move step on an LXC container is refused while MOS works on it, and
// when the plugin cannot ask MOS (HARDENING H4, platform review B3).
func TestMoveStepsRefuseWhileMOSWorksOnTheContainer(t *testing.T) {
	proc := testutil.TempDir(t)
	s := &Service{Federation: &federation.Overview{Inventory: inventory.New("http://127.0.0.1/api/v1")}, procRoot: proc}
	err := s.mosIdle(context.Background(), "web")
	if err == nil || !strings.Contains(err.Error(), "connect the MOS session") {
		t.Fatal("locked session:", err)
	}
	if err := os.MkdirAll(filepath.Join(proc, "41"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "41", "cmdline"), []byte("node\x00/usr/local/bin/mos-api_cli\x00lxc:backup\x00web\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.mosIdle(context.Background(), "web"); err == nil || err.Error() != "MOS is running lxc:backup for container web; try the move again when it has finished" {
		t.Fatal("command-line backup:", err)
	}
}
