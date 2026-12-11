package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
)

// The saved choice for workload controls (D-081) in the local status, with
// the network process separate (the default) and in one process. The file
// lives in the main process's state folder and is never copied to the
// network process's folder.

func checkKeepOnStatus(t *testing.T, cfg *config.Config) {
	t.Helper()
	waitFor(t, "the status to report workload controls", func() bool {
		r, err := query(t, cfg)
		return err == nil && r.WorkloadControls != nil
	})
	r, _ := query(t, cfg)
	if *r.WorkloadControls != (health.WorkloadControls{}) {
		t.Fatalf("a fresh server: %+v", *r.WorkloadControls)
	}
	path := filepath.Join(cfg.StateDir, control.ControlsFile)
	if err := os.WriteFile(path, []byte(`{"version":1,"wanted":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := query(t, cfg)
	if err != nil || r.WorkloadControls == nil || *r.WorkloadControls != (health.WorkloadControls{Wanted: true}) {
		t.Fatalf("saved on, no session: %+v %v", r.WorkloadControls, err)
	}
	raw, err := local(t, cfg, http.MethodPost, "/control", map[string]string{"node": "local", "operation": "status"})
	var v map[string]any
	if err != nil || json.Unmarshal(raw, &v) != nil || v["controls_wanted"] != true || v["unlocked"] != false || v["session"] != false {
		t.Fatalf("control status: %s %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.NetDir(), control.ControlsFile)); !os.IsNotExist(err) {
		t.Fatal("the choice reached the network process's folder:", err)
	}
}

func TestSplitStatusReportsSavedControls(t *testing.T) {
	n := startSplit(t, newMemLAN(), 5)
	checkKeepOnStatus(t, n.cfg)
}

func TestSingleProcessStatusReportsSavedControls(t *testing.T) {
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	checkKeepOnStatus(t, cfg)
}
