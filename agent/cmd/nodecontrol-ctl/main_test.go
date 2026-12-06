package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// With the agent stopped, "status" still says which MOS version the server
// runs and which ones this plugin version supports, so the page can explain
// an unsupported MOS instead of only "Agent not running".
func TestStoppedStatusExplainsAnUnsupportedMOS(t *testing.T) {
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.MOSReleasePath = filepath.Join(dir, "mos-release.json")
	read := func() map[string]any {
		var out map[string]any
		if err := json.Unmarshal(stoppedReport(cfg, errors.New("no socket")), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	testutil.WriteFile(t, cfg.MOSReleasePath, `{"mos":{"version":"0.7.0","channel":"stable"}}`)
	out := read()
	if out["status"] != "stopped" || out["mos_version"] != "0.7.0-stable" || out["mos_compatible"] != false {
		t.Fatalf("unsupported MOS: %v", out)
	}
	if list, _ := out["mos_supported"].([]any); len(list) < 2 || list[0] != "0.6.3-stable" {
		t.Fatalf("supported list: %v", out["mos_supported"])
	}
	testutil.WriteFile(t, cfg.MOSReleasePath, `{"mos":{"version":"0.6.4","channel":"stable"}}`)
	if out = read(); out["mos_compatible"] != true {
		t.Fatalf("supported MOS: %v", out)
	}
	// An unreadable release file: no version claimed, the list still given.
	cfg.MOSReleasePath = filepath.Join(dir, "missing.json")
	out = read()
	if _, has := out["mos_version"]; has || out["mos_supported"] == nil {
		t.Fatalf("missing release file: %v", out)
	}
}

func TestMetricsArguments(t *testing.T) {
	for args, want := range map[string]string{
		"local":                                  "/metrics/local",
		"local|--res|coarse":                     "/metrics/local?res=coarse",
		"cluster":                                "/metrics/cluster",
		"cluster|--current":                      "/metrics/cluster?current=1",
		"cluster|--since|eyJhIjp7fX0|--res|fine": "/metrics/cluster?res=fine&since=eyJhIjp7fX0",
		"node|0f8fad5b-d9cb-469f-a165-70867728950e|--res|coarse|--since|abc_-9": "/metrics/node/0f8fad5b-d9cb-469f-a165-70867728950e?res=coarse&since=abc_-9",
	} {
		if got, ok := metricsEndpoint(split(args)); !ok || got != want {
			t.Errorf("%s -> %q %v, want %q", args, got, ok, want)
		}
	}
	for _, args := range []string{"", "everything", "node", "node|../x", "node|a/b", "cluster|--res|hourly", "cluster|--res", "cluster|--since|a b", "cluster|--since|a&b=c",
		"cluster|--since", "local|--current", "local|--since|abc", "cluster|extra", "node|id|--since|a?b"} {
		if got, ok := metricsEndpoint(split(args)); ok {
			t.Errorf("%q accepted as %q", args, got)
		}
	}
	if run([]string{"metrics"}) != 2 || run([]string{"metrics", "cluster", "--bogus"}) != 2 {
		t.Error("bad metrics arguments must print usage")
	}
}

func split(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '|' {
			if i > start || len(s) > 0 {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
