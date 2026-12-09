package agent

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

func clusterStorage(t *testing.T, cfg *config.Config, scope string) federation.ClusterStorage {
	t.Helper()
	raw, err := local(t, cfg, http.MethodGet, "/storage/"+scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	var all federation.ClusterStorage
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return all
}

// With the agent in two halves, the storage report is the main half's and
// a paired server reads it over the LAN through the network half.
func TestSplitStorageReport(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	idB, _ := identity.Existing(b.cfg.StateDir)
	all := clusterStorage(t, a.cfg, "cluster")
	if len(all.Nodes) != 2 || !all.Nodes[0].Local {
		t.Fatalf("nodes: %+v", all.Nodes)
	}
	theirs := all.Nodes[1]
	if theirs.NodeID != idB.NodeID || theirs.Local || !theirs.Reachable || !theirs.Supported || theirs.Disks == nil || theirs.Pools == nil {
		t.Fatalf("paired server: %+v", theirs)
	}
	if only := clusterStorage(t, a.cfg, "local"); len(only.Nodes) != 1 || !only.Nodes[0].Local {
		t.Fatalf("local scope: %+v", only.Nodes)
	}
	if _, err := local(t, a.cfg, http.MethodGet, "/storage/other", nil); err == nil {
		t.Fatal("an unknown scope was answered")
	}
}

// A single-process agent answers the same route.
func TestStorageReportSingleProcess(t *testing.T) {
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	all := clusterStorage(t, cfg, "cluster")
	if len(all.Nodes) != 1 || all.Nodes[0].SMART != "none" || all.Nodes[0].History != "none" {
		t.Fatalf("report: %+v", all.Nodes)
	}
}

func TestStorageReadingForNotices(t *testing.T) {
	days := 9
	got := storageReading(storage.Answer{Pools: []storage.Pool{
		{Name: "tank", Parity: &storage.Parity{Running: true, GoodSync: 77, Sync: &storage.Run{Time: 99, Outcome: "error"}}, Forecast: storage.Forecast{State: "rising", Days: &days}},
		{Name: "media", Forecast: storage.Forecast{State: "learning"}},
	}})
	want := []alerts.PoolStorage{{Pool: "tank", Parity: true, Running: true, LastSync: 77, Rising: true, FullDays: 9}, {Pool: "media"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v", got)
	}
}
