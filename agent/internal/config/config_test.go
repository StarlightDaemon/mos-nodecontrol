package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaultsWhenNothingConfigured(t *testing.T) {
	dir := testutil.TempDir(t)
	c, err := Load(env(map[string]string{EnvSettings: filepath.Join(dir, "missing.json")}))
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != DefaultStateDir || c.RunDir != DefaultRunDir || c.LogPool != "" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if got := c.SocketPath(); got != "/run/mos-nodecontrol/agent.sock" {
		t.Fatalf("socket path %q", got)
	}
	if c.PoolMountPath() != "" {
		t.Fatal("no pool configured, expected empty mount path")
	}
}

func TestSettingsFileAndEnvPrecedence(t *testing.T) {
	dir := testutil.TempDir(t)
	settings := filepath.Join(dir, "settings.json")
	testutil.WriteFile(t, settings, `{"stateDir": "/srv/state-from-file", "logPool": "tank"}`)

	c, err := Load(env(map[string]string{EnvSettings: settings}))
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != "/srv/state-from-file" || c.LogPool != "tank" {
		t.Fatalf("file values not applied: %+v", c)
	}
	if c.PoolMountPath() != "/mnt/tank" {
		t.Fatalf("pool mount path %q", c.PoolMountPath())
	}

	c, err = Load(env(map[string]string{EnvSettings: settings, EnvStateDir: "/srv/state-from-env"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != "/srv/state-from-env" {
		t.Fatalf("env should override file, got %q", c.StateDir)
	}
}

func TestMalformedSettingsIsAnError(t *testing.T) {
	dir := testutil.TempDir(t)
	settings := filepath.Join(dir, "settings.json")
	testutil.WriteFile(t, settings, `{not json`)
	if _, err := Load(env(map[string]string{EnvSettings: settings})); err == nil {
		t.Fatal("malformed settings must not silently fall back to defaults")
	}
}

func TestStateDirInsideMOSConfigIsRefused(t *testing.T) {
	for _, p := range []string{"/boot/config", "/boot/config/nodecontrol", "/boot/config/../config/x"} {
		_, err := Load(env(map[string]string{EnvSettings: "/nonexistent/s.json", EnvStateDir: p}))
		if !errors.Is(err, ErrForbiddenStateDir) {
			t.Errorf("%s: want ErrForbiddenStateDir, got %v", p, err)
		}
	}
	// A look-alike sibling is fine.
	if _, err := Load(env(map[string]string{EnvSettings: "/nonexistent/s.json", EnvStateDir: "/boot/configuration"})); err != nil {
		t.Errorf("/boot/configuration should be allowed: %v", err)
	}
}

func TestStateDirInPluginStoreWarns(t *testing.T) {
	c, err := Load(env(map[string]string{EnvSettings: "/nonexistent/s.json", EnvStateDir: "/boot/optional/plugins/nodecontrol/state"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "uninstall") {
		t.Fatalf("want an uninstall warning, got %v", c.Warnings)
	}
}

func TestRelativePathsRefused(t *testing.T) {
	for _, k := range []string{EnvStateDir, EnvRunDir, EnvLogDir, EnvRelease, EnvMountInfo, EnvPoolsRoot} {
		if _, err := Load(env(map[string]string{EnvSettings: "/nonexistent/s.json", k: "relative/path"})); err == nil {
			t.Errorf("%s: relative path accepted", k)
		}
	}
}

func TestInvalidPoolNames(t *testing.T) {
	dir := testutil.TempDir(t)
	for _, name := range []string{"../etc", "a/b", " spaced", "-lead", ".."} {
		settings := filepath.Join(dir, "s.json")
		testutil.WriteFile(t, settings, `{"logPool": "`+name+`"}`)
		if _, err := Load(env(map[string]string{EnvSettings: settings})); err == nil {
			t.Errorf("pool name %q accepted", name)
		}
	}
}

func TestStatePoolRoot(t *testing.T) {
	c := Defaults()
	c.PoolsRoot = "/mnt"
	cases := map[string]string{
		"/mnt/tank/nodecontrol": "/mnt/tank",
		"/mnt/tank":             "/mnt/tank",
		"/mnt":                  "",
		"/boot/optional/x":      "",
		"/mntx/tank":            "",
	}
	for state, want := range cases {
		c.StateDir = state
		if got := c.StatePoolRoot(); got != want {
			t.Errorf("StateDir %s: StatePoolRoot = %q, want %q", state, got, want)
		}
	}
}

func TestRestoreLocationAfterPluginRemoval(t *testing.T) {
	dir := testutil.TempDir(t)
	c := Defaults()
	c.StateDir = filepath.Join(dir, "state")
	c.LogPool = "storage"
	path := filepath.Join(dir, "location")
	id := "bee7f951-4c2c-4201-9079-43373369ab13"
	if err := c.saveLocation(path, id); err != nil {
		t.Fatal(err)
	}
	restored := Defaults()
	if err := restored.restoreLocation(path); err != nil {
		t.Fatal(err)
	}
	if restored.StateDir != c.StateDir || restored.LogPool != "storage" || restored.ExpectedNodeID != id {
		t.Fatal(restored)
	}
	restored.StateDir = filepath.Join(dir, "different")
	if restored.restoreLocation(path) == nil {
		t.Fatal("silently switched identity")
	}
}

func TestDiscoveryAndIntroductionsHaveSeparateDefaults(t *testing.T) {
	dir := testutil.TempDir(t)
	settings := filepath.Join(dir, "settings.json")
	// A settings file from an earlier version has neither key.
	testutil.WriteFile(t, settings, `{"stateDir": "", "logPool": ""}`)
	c, err := Load(env(map[string]string{EnvSettings: settings}))
	if err != nil || !c.LAN || !c.Discovery || c.AcceptIntroductions {
		t.Fatalf("defaults: %+v, %v", c, err)
	}
	testutil.WriteFile(t, settings, `{"discovery": false, "acceptIntroductions": false}`)
	c, err = Load(env(map[string]string{EnvSettings: settings, EnvLAN: "off"}))
	if err != nil || c.LAN || c.Discovery || c.AcceptIntroductions {
		t.Fatalf("turned off: %+v, %v", c, err)
	}
}
