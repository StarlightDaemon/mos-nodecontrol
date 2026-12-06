package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The state pool mounts after the agent started. The notification settings
// saved on it take effect once the node identity is ready, without a
// restart, in one process and in two.
func TestAlertSettingsFollowALatePoolMount(t *testing.T) {
	for name, split := range map[string]bool{"single process": false, "two processes": true} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			pool := filepath.Join(cfg.PoolsRoot, "tank")
			cfg.StateDir = filepath.Join(pool, "nodecontrol")
			r := start(t, cfg, Options{Split: split, InitialBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
			waitFor(t, "the agent to answer while the pool is missing", func() bool {
				rep, err := query(t, cfg)
				return err == nil && rep.NodeID == nil
			})
			if v := alertsView(t, cfg); v.Settings.Any() {
				t.Fatalf("settings before the pool is there: %+v", v.Settings)
			}

			// The pool appears with settings saved on it earlier.
			if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := alerts.Save(cfg.StateDir, alerts.Settings{Peers: true, MemoryPercent: 90}); err != nil {
				t.Fatal(err)
			}
			testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+"91 28 8:17 / "+pool+" rw - ext4 /dev/sdb1 rw\n")
			waitFor(t, "the node identity", func() bool {
				rep, err := query(t, cfg)
				return err == nil && rep.NodeID != nil
			})
			waitFor(t, "the saved notification settings to apply", func() bool {
				s := alertsView(t, cfg).Settings
				return s.Peers && s.MemoryPercent == 90
			})
			_ = r.stop(t)
		})
	}
}
