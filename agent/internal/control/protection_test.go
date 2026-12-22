package control

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

func TestStorageProtectionOnLocalDesktopOnly(t *testing.T) {
	n := newPeer(t, 1)
	f := secondPool(t, n, "private-location")
	f.host(t, n, false)
	approvePool(t, n, "private-location")
	desk, records := adminDesk(t, n)
	cfg := n.s.Config
	logPath := filepath.Join(cfg.PoolMountPath(), config.PoolLogSubdir, config.LogFileName)
	n.s.LogDestination = func() (string, bool) { return logPath, false }
	seen := map[string]bool{}
	n.s.protection.check = func(ctx context.Context, table, pool, dir string) mos.Protection {
		if table != cfg.MountInfoPath || ctx.Err() != nil {
			t.Fatal("bad check")
		}
		seen[dir] = true
		switch pool {
		case cfg.PoolMountPath():
			return mos.DirectDevice
		case f.root:
			return mos.ActiveLUKS2
		}
		return "private-native-output"
	}
	req := desktopRequest{Action: "storage-protection"}
	read := func() protectionView {
		t.Helper()
		w := desk(req)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "/") {
			t.Fatal("private or invalid response", w.Code)
		}
		var result protectionView
		must(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result
	}
	if w := callDesk(t, n.s, encryptRequest(t, n.s, req)); w.Code != http.StatusForbidden || len(seen) != 0 {
		t.Fatal("unauthenticated probe")
	}
	got := read()
	if got.Tasks != mos.DirectDevice || got.Transfers != mos.DirectDevice || got.Logs != mos.DirectDevice ||
		got.LXC != mos.ActiveLUKS2 || !seen[f.base] || !seen[filepath.Dir(logPath)] || !seen[filepath.Join(cfg.PoolMountPath(), ".mos-nodecontrol", "tasks")] {
		t.Fatal("wrong protected directories", got)
	}
	n.s.LogDestination = func() (string, bool) { return "private-fallback", true }
	f.volume = "changed"
	if other := read(); other.Logs != "fallback" || other.LXC != mos.UnknownProtection {
		t.Fatal("fallback or replaced volume not detected", other)
	}
	expireDuringRead(t, n, desk, req)
	if len(recorded(records)) != 0 {
		t.Fatal("persistent diagnostics")
	}
	for _, action := range []string{"storage-protection", "pool-protection"} {
		if w := desk(desktopRequest{Action: action, Address: "/private-path"}); w.Code == 200 {
			t.Fatal("arbitrary path")
		}
	}
}

func TestPoolProtectionBeforeFirstSelection(t *testing.T) {
	n := newPeer(t, 2)
	desk, records := adminDesk(t, n)
	cfg := *n.s.Config
	pool := cfg.PoolMountPath()
	cfg.NeedsPoolSetup = true
	cfg.LogPool = ""
	// The background service keeps its original configuration.
	saved := n.s.Config
	n.s.Config = &cfg
	defer func() { n.s.Config = saved }()
	calls := 0
	n.s.protection.check = func(_ context.Context, table, path, dir string) mos.Protection {
		calls++
		if path != pool || dir != "" || table != cfg.MountInfoPath {
			t.Fatal("unsafe query")
		}
		return mos.ActiveLUKS2
	}
	for _, bad := range []string{"", "../pool", "unmounted", "/private-path", "pool/."} {
		if w := desk(desktopRequest{Action: "pool-protection", Address: bad}); w.Code == 200 || calls != 0 {
			t.Fatal("inspected an unlisted candidate")
		}
	}
	req := desktopRequest{Action: "pool-protection", Address: "pool"}
	w := desk(req)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"pool":"luks2"}` || calls != 1 {
		t.Fatal("no candidate result", w.Code)
	}
	expireDuringRead(t, n, desk, req)
	if calls != 2 || len(recorded(records)) != 0 || cfg.LogPool != "" {
		t.Fatal("check changed settings")
	}
	if w := desk(desktopRequest{Action: "storage-protection"}); w.Code == 200 {
		t.Fatal("review before selection")
	}
}
