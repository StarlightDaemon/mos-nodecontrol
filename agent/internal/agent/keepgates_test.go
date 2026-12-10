package agent

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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

// With the state folder on the boot device the start-up rewrite writes
// nothing there: no rewritten check, no copy of the program (CANDFIX round
// 2, R-08; the runtime helper refuses LXC steps there, P-01).
func TestStartUpLeavesChecksOnTheBootDevice(t *testing.T) {
	boot := testutil.TempDir(t)
	old := bootRoot
	bootRoot = boot
	t.Cleanup(func() { bootRoot = old })
	state := filepath.Join(boot, "optional", "mos-nodecontrol")
	auth := filepath.Join(state, "authority")
	if err := os.MkdirAll(auth, 0o700); err != nil {
		t.Fatal(err)
	}
	const id = "11111111-2222-4333-8444-555555555555"
	hook := filepath.Join(auth, id+".hook")
	check := []byte("#!/bin/sh\nexec " + migration.InstalledProgram + " may-start " + id + "\n")
	if err := os.WriteFile(hook, check, 0o700); err != nil {
		t.Fatal(err)
	}
	profiles, _ := json.Marshal([]control.Profile{{ID: id, Kind: "lxc", Name: "web"}})
	if err := os.WriteFile(filepath.Join(state, "profiles.json"), profiles, 0o600); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(testutil.TempDir(t), "nodecontrold")
	if err := os.WriteFile(program, []byte("program"), 0o755); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	keepGates(state, program, slog.New(slog.NewTextHandler(&logged, nil)))
	if got, _ := os.ReadFile(hook); !bytes.Equal(got, check) {
		t.Fatalf("the check on the boot device was rewritten:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(auth, "nodecontrold")); !os.IsNotExist(err) {
		t.Fatalf("the program was copied to the boot device: %v", err)
	}
	if !strings.Contains(logged.String(), "on the boot device") {
		t.Fatalf("log: %s", logged.String())
	}
	// The same folder outside the boot device is brought up to date.
	bootRoot = filepath.Join(boot, "elsewhere")
	keepGates(state, program, slog.New(slog.NewTextHandler(&logged, nil)))
	if got, _ := os.ReadFile(hook); bytes.Equal(got, check) {
		t.Fatal("outside the boot device the check was not rewritten, so this test proves nothing")
	}
}
