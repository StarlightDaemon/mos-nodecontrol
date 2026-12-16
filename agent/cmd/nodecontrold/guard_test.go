package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A container that carries another container's start check (a copy, or a
// backup restored under another name) is refused before anything else is
// read (HARDENING H3).
func TestMayStartRefusesAnotherContainerName(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	t.Setenv("NODECONTROL_SETTINGS", "/nonexistent/settings.json")
	for _, env := range []string{"web2", "", "Web"} {
		t.Setenv("LXC_NAME", env)
		err := mayStart([]string{id, "web"})
		if err == nil || !strings.Contains(err.Error(), "carries the MOS NodeControl start check of container \"web\"") {
			t.Fatalf("LXC_NAME=%q: %v", env, err)
		}
	}
	for _, bad := range [][]string{{}, {id, "a b"}, {id, "web", "x"}, {id, "-web"}} {
		if err := mayStart(bad); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	// The right name goes on to the authority checks, which fail closed here.
	t.Setenv("LXC_NAME", "web")
	if err := mayStart([]string{id, "web"}); err == nil || strings.Contains(err.Error(), "carries") {
		t.Fatalf("matching name: %v", err)
	}
}

// guardState makes a server whose state is on a mounted pool, with an
// identity and an authority folder, and points the decision program at it.
func guardState(t *testing.T) (migration.Ledger, string) {
	t.Helper()
	dir := testutil.TempDir(t)
	pools := filepath.Join(dir, "mnt")
	state := filepath.Join(pools, "tank", ".mos-nodecontrol", "identity")
	if err := os.MkdirAll(filepath.Join(state, "authority"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{state, filepath.Join(state, "authority")} {
		if err := os.Chmod(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	id, _, err := identity.LoadOrCreate(state)
	if err != nil {
		t.Fatal(err)
	}
	release, mounts, settings := filepath.Join(dir, "release.json"), filepath.Join(dir, "mountinfo"), filepath.Join(dir, "settings.json")
	testutil.WriteFile(t, release, `{"mos":{"version":"0.6.4","channel":"stable"}}`)
	testutil.WriteFile(t, mounts, "28 1 0:25 / / rw - rootfs rootfs rw\n40 28 0:30 / "+filepath.Join(pools, "tank")+" rw - ext4 /dev/sda1 rw\n")
	testutil.WriteFile(t, settings, `{"stateDir":"`+state+`"}`)
	t.Setenv(config.EnvSettings, settings)
	t.Setenv(config.EnvRelease, release)
	t.Setenv(config.EnvMountInfo, mounts)
	t.Setenv(config.EnvPoolsRoot, pools)
	t.Setenv(config.EnvStateDir, "")
	return migration.Ledger{Dir: filepath.Join(state, "authority"), Node: id.NodeID}, mounts
}

// refused: the start check's refusal, with the words for its cause.
func refused(err error, words string) bool {
	return errors.Is(err, migration.ErrAuthority) && strings.HasPrefix(err.Error(), "start refused: ") && strings.Contains(err.Error(), words)
}

type quarantined struct{}

func (quarantined) Quarantine(migration.Grant) error { return nil }
func (quarantined) Prepare(migration.Grant) error    { return nil }

// A container this server owns is allowed to start: by the one-argument call
// every start check makes since C-01 (and 0.9.20's), and by the two-argument
// call of development builds' checks not yet rewritten, when the name matches.
// A fenced one, one on an unmounted pool and a wrongly named one are refused.
func TestMayStartAllowsAnOwnedContainer(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	ledger, mounts := guardState(t)
	t.Setenv("LXC_NAME", "web")
	if err := mayStart([]string{id}); !refused(err, "may not start on this server") {
		t.Fatalf("not adopted: %v", err)
	}
	if err := ledger.Adopt(id); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{id}, {id, "web"}} {
		if err := mayStart(args); err != nil {
			t.Fatalf("owned container refused (%q): %v", args, err)
		}
	}
	t.Setenv("LXC_NAME", "web2")
	if err := mayStart([]string{id, "web"}); err == nil || !strings.Contains(err.Error(), "carries") {
		t.Fatalf("wrong name: %v", err)
	}
	t.Setenv("LXC_NAME", "web")
	// The pool not mounted: refused.
	testutil.WriteFile(t, mounts, "28 1 0:25 / / rw - rootfs rootfs rw\n")
	if err := mayStart([]string{id}); !refused(err, "records is not mounted") {
		t.Fatalf("pool not mounted: %v", err)
	}
	ledger, _ = guardState(t)
	if err := ledger.Adopt(id); err != nil {
		t.Fatal(err)
	}
	g := migration.Grant{Transaction: "22222222-2222-4333-8444-555555555555", Workload: id, Source: ledger.Node,
		Destination: "33333333-2222-4333-8444-555555555555", Epoch: 2}
	if err := ledger.Fence(g, quarantined{}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{id}, {id, "web"}} {
		if err := mayStart(args); !refused(err, "could run it twice") {
			t.Fatalf("fenced container allowed (%q): %v", args, err)
		}
	}
}
