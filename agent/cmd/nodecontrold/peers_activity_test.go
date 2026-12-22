package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A link removed with `nodecontrold peers revoke` while the agent runs shows
// in the Activity view as done at the console (D-060), and the note file is
// gone afterwards.
func TestConsoleRevokeIsRecorded(t *testing.T) {
	// Seed a previously linked peer before the supervisor closes enrollment.
	// Its health socket can answer while that startup check is still running.
	dir := testutil.TempDir(t)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	pin := "ab" + string(bytes.Repeat([]byte("c"), 62))
	peer := federation.Peer{NodeID: "44444444-4444-4444-8444-444444444444", Fingerprint: pin, Endpoint: "10.0.0.5:9443"}
	if err := federation.SetPairingLock(state, false); err != nil {
		t.Fatal(err)
	}
	if err := (federation.FileRegistry{Dir: state}).Add(peer, federation.PairingWindowID(state)); err != nil {
		t.Fatal(err)
	}
	if err := federation.SetPairingLock(state, true); err != nil {
		t.Fatal(err)
	}
	a := startAgentIn(t, `{}`, dir)
	eventually(t, "the agent's socket", func() bool { _, err := a.report(); return err == nil })
	for k, v := range map[string]string{
		config.EnvSettings: filepath.Join(a.dir, "settings.json"), config.EnvStateDir: state,
		config.EnvRunDir: filepath.Join(a.dir, "r"), config.EnvLogDir: filepath.Join(a.dir, "log"),
		config.EnvRelease: filepath.Join(a.dir, "release.json"), config.EnvMountInfo: filepath.Join(a.dir, "mountinfo"),
		config.EnvPoolsRoot: filepath.Join(a.dir, "mnt"), config.EnvLAN: "off",
	} {
		t.Setenv(k, v)
	}
	var out bytes.Buffer
	if err := peers([]string{"revoke", pin}, nil, &out); err != nil {
		t.Fatalf("revoke: %v (%s)", err, out.String())
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected output: %s", out.String())
	}
	var found *audit.Entry
	eventually(t, "the console entry", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw, err := health.Request(ctx, a.sock, http.MethodGet, "/activity/local", "")
		if err != nil {
			return false
		}
		var answer federation.ClusterActivity
		if json.Unmarshal(raw, &answer) != nil || len(answer.Nodes) == 0 {
			return false
		}
		for _, e := range answer.Nodes[0].Entries {
			if e.Kind == audit.PeerRemoved && e.Subject == pin {
				found = &e
				return true
			}
		}
		return false
	})
	if found.Actor != audit.Console || found.Detail != "console" {
		t.Fatalf("entry: %+v", *found)
	}
	if _, err := os.Stat(filepath.Join(state, audit.PendingFile)); !os.IsNotExist(err) {
		t.Fatalf("note file left behind: %v", err)
	}
}
