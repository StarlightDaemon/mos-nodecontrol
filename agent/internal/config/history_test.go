package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// loadSettings writes a settings file with the given content and loads it
// with the pools root and state folder of this test.
func loadSettings(t *testing.T, content string) (*Config, error) {
	t.Helper()
	settings := filepath.Join(testutil.TempDir(t), "settings.json")
	testutil.WriteFile(t, settings, content)
	return Load(env(map[string]string{
		EnvSettings:  settings,
		EnvPoolsRoot: "/pools",
		EnvStateDir:  "/pools/tank/state",
	}))
}

func TestHistoryDefaults(t *testing.T) {
	d := Defaults()
	if !d.SaveHistory || d.HistorySaveEvery != 10*time.Minute || d.MetricsExportFile != "" || d.ExportPoolRoot() != "" {
		t.Fatalf("defaults: %+v", d)
	}
	// A settings file from an earlier version has none of the keys.
	for _, content := range []string{`{}`, `{"stateDir": ""}`, `{"longPairingCode": true, "notifyTasks": true}`} {
		c, err := loadSettings(t, content)
		if err != nil {
			t.Fatalf("%s: %v", content, err)
		}
		if !c.SaveHistory || c.HistorySaveEvery != 10*time.Minute || c.MetricsExportFile != "" || c.ExportPoolRoot() != "" {
			t.Fatalf("%s: %+v", content, c)
		}
	}
	// No settings file at all.
	c, err := Load(env(map[string]string{EnvSettings: filepath.Join(testutil.TempDir(t), "missing.json")}))
	if err != nil || !c.SaveHistory || c.HistorySaveEvery != 10*time.Minute {
		t.Fatalf("missing file: %v %+v", err, c)
	}
}

func TestSaveHistoryCanBeTurnedOff(t *testing.T) {
	for content, want := range map[string]bool{`{"saveHistory": false}`: false, `{"saveHistory": true}`: true, `{}`: true} {
		c, err := loadSettings(t, content)
		if err != nil || c.SaveHistory != want {
			t.Fatalf("%s: %v, save history %v", content, err, c != nil && c.SaveHistory)
		}
	}
}

func TestHistorySaveMinutes(t *testing.T) {
	for content, want := range map[string]time.Duration{
		`{"historySaveMinutes": 1}`:    time.Minute,
		`{"historySaveMinutes": 1440}`: 24 * time.Hour,
		`{"historySaveMinutes": 30}`:   30 * time.Minute,
		`{"historySaveMinutes": 0}`:    10 * time.Minute, // 0 is the default
	} {
		c, err := loadSettings(t, content)
		if err != nil || c.HistorySaveEvery != want {
			t.Fatalf("%s: %v, want every %v", content, err, want)
		}
	}
	for _, content := range []string{`{"historySaveMinutes": -1}`, `{"historySaveMinutes": 1441}`, `{"historySaveMinutes": 100000}`} {
		c, err := loadSettings(t, content)
		if err == nil || c != nil {
			t.Fatalf("%s accepted", content)
		}
		if !strings.Contains(err.Error(), "historySaveMinutes") {
			t.Fatalf("%s: the message does not name the setting: %v", content, err)
		}
	}
}

func TestMetricsExportFile(t *testing.T) {
	setting := func(path string) string {
		raw, _ := json.Marshal(map[string]string{"metricsExportFile": path})
		return string(raw)
	}
	for path, pool := range map[string]string{
		"/pools/tank/metrics.prom":               "/pools/tank",
		"/pools/tank/exporter/textfile/mos.prom": "/pools/tank",
		"/pools/media/nodecontrol.prom":          "/pools/media",
	} {
		c, err := loadSettings(t, setting(path))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if c.MetricsExportFile != path || c.ExportPoolRoot() != pool {
			t.Fatalf("%s: file %q, pool root %q, want %q", path, c.MetricsExportFile, c.ExportPoolRoot(), pool)
		}
	}
	for what, path := range map[string]string{
		"relative":                "tank/metrics.prom",
		"relative with dot":       "./pools/tank/metrics.prom",
		"with ..":                 "/pools/tank/../tank/metrics.prom",
		"with .. out of the pool": "/pools/tank/../../etc/metrics.prom",
		"double slash":            "/pools//tank/metrics.prom",
		"trailing slash":          "/pools/tank/metrics.prom/",
		"not .prom":               "/pools/tank/metrics.txt",
		"no extension":            "/pools/tank/metrics",
		"prom in the middle":      "/pools/tank/metrics.prom.txt",
		"directly in pools root":  "/pools/metrics.prom",
		"the pools root itself":   "/pools",
		"outside the pools root":  "/srv/tank/metrics.prom",
		"look-alike root":         "/pools2/tank/metrics.prom",
		"in the state folder":     "/pools/tank/state/metrics.prom",
		"below the state folder":  "/pools/tank/state/sub/metrics.prom",
	} {
		c, err := loadSettings(t, setting(path))
		if err == nil || c != nil {
			t.Errorf("%s: %q accepted", what, path)
			continue
		}
		if !strings.Contains(err.Error(), "metricsExportFile") {
			t.Errorf("%s: the message does not name the setting: %v", what, err)
		}
	}
	// Next to the state folder, not in it, is fine.
	if _, err := loadSettings(t, setting("/pools/tank/state2/metrics.prom")); err != nil {
		t.Errorf("a folder that only starts like the state folder: %v", err)
	}
}
