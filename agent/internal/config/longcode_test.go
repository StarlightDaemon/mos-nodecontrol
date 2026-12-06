package config

import (
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The long pairing code is off unless the settings file turns it on. A
// settings file from an earlier version has no such key.
func TestLongPairingCodeSetting(t *testing.T) {
	for content, want := range map[string]bool{`{"stateDir": ""}`: false, `{"longPairingCode": false}`: false, `{"longPairingCode": true}`: true} {
		settings := filepath.Join(testutil.TempDir(t), "settings.json")
		testutil.WriteFile(t, settings, content)
		c, err := Load(env(map[string]string{EnvSettings: settings}))
		if err != nil || c.LongPairingCode != want {
			t.Fatalf("%s: %v, long code %v", content, err, c != nil && c.LongPairingCode)
		}
	}
	if Defaults().LongPairingCode {
		t.Fatal("the long code is on by default")
	}
}
