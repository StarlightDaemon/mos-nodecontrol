package config

// OL-019: MOS copies settings.json only at the first install, so a key added
// in a later release is absent on every server installed before it. These
// tests hold the rule that follows: every key is optional, an unknown key is
// ignored, and every key the agent reads is in the settings reference.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// loadText loads a settings file with the given content.
func loadText(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(testutil.TempDir(t), "settings.json")
	testutil.WriteFile(t, path, content)
	return Load(env(map[string]string{EnvSettings: path}))
}

// sameAsDefaults compares every resolved value with the built-in defaults,
// apart from the path of the settings file itself.
func sameAsDefaults(t *testing.T, what string, c *Config) {
	t.Helper()
	want := Defaults()
	want.SettingsPath = c.SettingsPath
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("%s: not the defaults:\n got  %+v\n want %+v", what, *c, *want)
	}
}

func TestEveryKeyAbsentGivesTheDefaults(t *testing.T) {
	for what, content := range map[string]string{
		"an empty object":            `{}`,
		"an object with white space": "{\n}\n",
		"every text key empty":       `{"stateDir": "", "logPool": "", "peerListen": "", "mosAPIBase": "", "metricsExportFile": ""}`,
	} {
		c, err := loadText(t, content)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		sameAsDefaults(t, what, c)
	}
	// The defaults themselves, by value: a change here is a change for every
	// server that was installed before the key existed.
	d := Defaults()
	if !d.Discovery || !d.AcceptIntroductions || !d.Privsep || !d.SaveHistory || d.LongPairingCode || d.NotifyTasks {
		t.Fatalf("switch defaults changed: %+v", *d)
	}
	if d.HistorySaveEvery.Minutes() != 10 || d.PrivsepUser != 60931 || d.MetricsExportFile != "" || d.LogPool != "" || d.PeerListen != "" ||
		d.StateDir != "/boot/optional/mos-nodecontrol" || d.MOSAPIBase != "http://127.0.0.1/api/v1" {
		t.Fatalf("value defaults changed: %+v", *d)
	}
}

func TestUnknownKeysAreIgnored(t *testing.T) {
	c, err := loadText(t, `{"aKeyFromALaterRelease": true, "another": {"nested": [1, 2, 3]}, "statedir_misspelt": 7, "": null}`)
	if err != nil {
		t.Fatal("a file with only unknown keys must load:", err)
	}
	sameAsDefaults(t, "only unknown keys", c)

	c, err = loadText(t, `{"aKeyFromALaterRelease": "x", "logPool": "tank", "discovery": false}`)
	if err != nil {
		t.Fatal(err)
	}
	if c.LogPool != "tank" || c.Discovery {
		t.Fatalf("known keys beside unknown ones were not applied: %+v", *c)
	}
	want := Defaults()
	want.SettingsPath, want.LogPool, want.Discovery = c.SettingsPath, "tank", false
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("an unknown key changed something else:\n got  %+v\n want %+v", *c, *want)
	}
}

// Each key alone, with a value that is not its default: it is applied, and
// every other value keeps its default.
func TestEachKeyAloneLeavesTheOthersAtTheirDefaults(t *testing.T) {
	cases := map[string]struct {
		value string
		apply func(*Config)
	}{
		"stateDir":             {`"/srv/nodecontrol"`, func(c *Config) { c.StateDir = "/srv/nodecontrol" }},
		"logPool":              {`"tank"`, func(c *Config) { c.LogPool = "tank" }},
		"peerListen":           {`"10.0.0.5:9443"`, func(c *Config) { c.PeerListen = "10.0.0.5:9443" }},
		"mosAPIBase":           {`"http://127.0.0.1:8080/api/v1"`, func(c *Config) { c.MOSAPIBase = "http://127.0.0.1:8080/api/v1" }},
		"notifyTasks":          {`true`, func(c *Config) { c.NotifyTasks = true }},
		"discovery":            {`false`, func(c *Config) { c.Discovery = false }},
		"acceptIntroductions":  {`false`, func(c *Config) { c.AcceptIntroductions = false }},
		"longPairingCode":      {`true`, func(c *Config) { c.LongPairingCode = true }},
		"privsep":              {`false`, func(c *Config) { c.Privsep = false }},
		"privsepUser":          {`61000`, func(c *Config) { c.PrivsepUser = 61000 }},
		"saveHistory":          {`false`, func(c *Config) { c.SaveHistory = false }},
		"historySaveMinutes":   {`60`, func(c *Config) { c.HistorySaveEvery = 60 * 60 * 1e9 }},
		"metricsExportFile":    {`"/mnt/tank/metrics/nodecontrol.prom"`, func(c *Config) { c.MetricsExportFile = "/mnt/tank/metrics/nodecontrol.prom" }},
		"metricsExportSeconds": {`900`, func(c *Config) { c.MetricsExportEvery = 900 * 1e9 }},
	}
	for _, key := range settingsKeys() {
		one, ok := cases[key]
		if !ok {
			t.Errorf("settings key %q has no case in this test: add one with a value that is not its default", key)
			continue
		}
		c, err := loadText(t, `{"`+key+`": `+one.value+`}`)
		if err != nil {
			t.Errorf("%s alone: %v", key, err)
			continue
		}
		want := Defaults()
		want.SettingsPath = c.SettingsPath
		one.apply(want)
		if !reflect.DeepEqual(c, want) {
			t.Errorf("%s alone:\n got  %+v\n want %+v", key, *c, *want)
		}
	}
	if len(cases) != len(settingsKeys()) {
		t.Errorf("this test has %d cases for %d settings keys", len(cases), len(settingsKeys()))
	}
}

// The settings file the release ships must itself be only optional keys at
// their defaults: it is what a first install copies.
func TestTheShippedSettingsFileGivesTheDefaults(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := loadText(t, string(data))
	if err != nil {
		t.Fatal(err)
	}
	sameAsDefaults(t, "the shipped settings.json", c)
}

// settingsKeys lists the JSON names of the Settings struct: the only keys
// Load reads from the file.
func settingsKeys() []string {
	var keys []string
	typ := reflect.TypeOf(Settings{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

// Every key the agent reads has a row in docs/SETTINGS.md, and every row
// there is a key the agent reads.
func TestEveryKeyIsInTheSettingsReference(t *testing.T) {
	typ := reflect.TypeOf(Settings{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || !f.IsExported() {
			t.Errorf("Settings.%s needs a json name: every field is a key of the file", f.Name)
		}
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "SETTINGS.md"))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([A-Za-z]+)` \\|").FindAllStringSubmatch(string(doc), -1) {
		listed = append(listed, m[1])
	}
	sort.Strings(listed)
	if keys := settingsKeys(); !reflect.DeepEqual(keys, listed) {
		t.Fatalf("docs/SETTINGS.md and the Settings struct differ:\n the agent reads %v\n the reference lists %v", keys, listed)
	}
	// Load must not be switched to refusing unknown keys.
	src, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "DisallowUnknownFields") {
		t.Fatal("config.go refuses unknown settings keys; a settings file from a newer release would stop the agent")
	}
}
