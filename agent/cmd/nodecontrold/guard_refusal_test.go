package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The start hook allows an owned container only on a MOS version this plugin
// supports (G1b; OL-038, D-043). After a MOS update to an unlisted version, or
// with no readable release file, an owned container is refused at boot: the
// plugin's start checks and fences were proved only on the listed versions.
func TestMayStartRefusesUnsupportedMOS(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	ledger, _ := guardState(t)
	if err := ledger.Adopt(id); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LXC_NAME", "web")
	release := os.Getenv(config.EnvRelease)
	if err := mayStart([]string{id}); err != nil {
		t.Fatalf("control: owned container on a supported version refused: %v", err)
	}
	for _, body := range []string{
		`{"mos":{"version":"0.6.2","channel":"stable"}}`,
		`{"mos":{"version":"0.6.5","channel":"stable"}}`,
		`{"mos":{"version":"0.6.4","channel":"beta"}}`,
		`{"mos":{"version":"0.6.4","channel":"alpha.4"}}`,
		`{"version":"0.7.0","channel":"stable"}`,
		`{"mos":{"version":"","channel":"stable"}}`,
		`{"mos":`,
		``,
	} {
		testutil.WriteFile(t, release, body)
		for _, args := range [][]string{{id}, {id, "web"}} {
			if err := mayStart(args); err != migration.ErrAuthority {
				t.Fatalf("release %q, %q: %v", body, args, err)
			}
		}
	}
	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	if err := mayStart([]string{id}); err != migration.ErrAuthority {
		t.Fatalf("no release file: %v", err)
	}
	testutil.WriteFile(t, release, `{"mos":{"version":"0.6.3","channel":"stable"}}`)
	if err := mayStart([]string{id}); err != nil {
		t.Fatalf("control: owned container on 0.6.3-stable refused: %v", err)
	}
}

// Without the node identity the hook cannot tell which ledger is its own, so
// it refuses rather than guess (guard.go identity check).
func TestMayStartRefusesWithoutIdentity(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	ledger, _ := guardState(t)
	if err := ledger.Adopt(id); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LXC_NAME", "web")
	state := filepath.Dir(ledger.Dir)
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "authority" {
			if err := os.RemoveAll(filepath.Join(state, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := mayStart([]string{id}); err != migration.ErrAuthority {
		t.Fatalf("no identity: %v", err)
	}
}
