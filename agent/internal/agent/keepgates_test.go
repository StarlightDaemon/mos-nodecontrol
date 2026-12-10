package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// An update from 0.9.20: at start-up, once the identity is ready, the agent
// rewrites 0.9.20's start check with the container name from profiles.json
// and keeps a copy of the decision program beside it (HARDENING H2, H3).
func TestStartUpRewritesOldStartChecks(t *testing.T) {
	cfg := testConfig(t)
	const id = "11111111-2222-4333-8444-555555555555"
	auth := filepath.Join(cfg.StateDir, "authority")
	if err := os.MkdirAll(auth, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(auth, id+".hook")
	old := []byte("#!/bin/sh\nexec " + migration.InstalledProgram + " may-start " + id + "\n")
	if err := os.WriteFile(hook, old, 0o700); err != nil {
		t.Fatal(err)
	}
	profiles, err := json.Marshal([]control.Profile{{ID: id, Kind: "lxc", Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "profiles.json"), profiles, 0o600); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(testutil.TempDir(t), "nodecontrold")
	if err := os.WriteFile(program, []byte("decision program"), 0o755); err != nil {
		t.Fatal(err)
	}
	start(t, cfg, Options{GateProgram: program})
	want := migration.GateScript(cfg.StateDir, id, "web")
	waitFor(t, "start check rewritten", func() bool {
		b, _ := os.ReadFile(hook)
		return bytes.Equal(b, want)
	})
	waitFor(t, "decision program kept", func() bool {
		b, _ := os.ReadFile(filepath.Join(auth, migration.KeptProgram))
		return string(b) == "decision program"
	})
	if !bytes.Contains(want, []byte("may-start "+id+"; fi")) || !bytes.Contains(want, []byte("\"$LXC_NAME\" != 'web'")) {
		t.Fatalf("rewritten check does not keep the one-argument call and the name check:\n%s", want)
	}
}
