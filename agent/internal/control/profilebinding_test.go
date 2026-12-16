package control

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// A server's move profile names the servers it may exchange a workload with.
// These tests send correctly signed requests from a server the profile does
// not name, and check that the profile, not the signature alone, decides.

// moveOffer is a signed-request body for one step of a move from source to
// destination.
func moveOffer(source, destination testPeer, workload, kind, layout string) []byte {
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: source.id.NodeID, Destination: destination.id.NodeID, Epoch: 2, Digest: strings.Repeat("0", 64)}
	o := offer{Grant: g, Layout: layout}
	o.Guest.ID, o.Guest.Kind = workload, kind
	body, _ := json.Marshal(o)
	return body
}

// The move profile must name the sender (move.go, profile()): B signs a
// preflight and an activation check for a workload whose profile on A names
// only C, and A refuses both for that reason.
func TestMoveProfileMustNameTheSender(t *testing.T) {
	a, b, c := threePaired(t)
	workload := uuid.NewString()
	fixture(t, a, c, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0o700))
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "target-check" {
			*out.(*migration.Target) = fixtureTarget
		}
		return nil
	}
	const refusal = "matching local migration profile and approved peer required"
	body := moveOffer(b, a, workload, "lxc", "")
	if code, answer := deliverMethod(a, "POST", b.id.NodeID, "preflight", body, signAs(t, b, a, "POST", "preflight", body)); code == http.StatusOK || !strings.Contains(answer, refusal) {
		t.Fatalf("preflight from a server the profile does not name: %d %s", code, answer)
	}
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: b.id.NodeID, Destination: a.id.NodeID, Epoch: 2, Digest: strings.Repeat("0", 64)}
	grant, _ := json.Marshal(g)
	if code, answer := deliverMethod(a, "POST", b.id.NodeID, "verify-activation", grant, signAs(t, b, a, "POST", "verify-activation", grant)); code == http.StatusOK || !strings.Contains(answer, refusal) {
		t.Fatalf("verify-activation from a server the profile does not name: %d %s", code, answer)
	}
	if phase, _, _, err := a.s.ledger().Status(workload); err != nil || phase != "" {
		t.Fatalf("the refused requests left an authority record: %q %v", phase, err)
	}
	// Named by the profile, B's preflight gets past the profile.
	fixture(t, a, b, workload)
	body = moveOffer(b, a, workload, "lxc", "")
	if code, answer := deliverMethod(a, "POST", b.id.NodeID, "preflight", body, signAs(t, b, a, "POST", "preflight", body)); strings.Contains(answer, refusal) {
		t.Fatalf("preflight from the server the profile names: %d %s", code, answer)
	}
}

// askProof asks n, in from's name and signed by it, whether n owns workload
// under that name and kind.
func askProof(t *testing.T, n, from testPeer, workload, name, kind string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"id": workload, "name": name, "kind": kind})
	return deliverMethod(n, "POST", from.id.NodeID, "placement-proof", body, signAs(t, from, n, "POST", "placement-proof", body))
}

// The placement proof (profiles.go, placementProof) says yes only to a
// server the profile names, only for the profile's own name and kind, and
// only while this server may start the workload.
func TestPlacementProofAnswersOnlyTheNamedServer(t *testing.T) {
	a, b, c := threePaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0o700))
	must(t, a.s.ledger().Adopt(workload))
	if code, answer := askProof(t, a, b, workload, "guest", "lxc"); code != http.StatusOK || answer != "true" {
		t.Fatalf("the proof to the server the profile names: %d %s", code, answer)
	}
	if code, answer := askProof(t, a, c, workload, "guest", "lxc"); answer == "true" {
		t.Fatalf("the proof to a server the profile does not name: %d %s", code, answer)
	}
	if code, answer := askProof(t, a, b, workload, "other", "lxc"); answer != "false" {
		t.Fatalf("the proof for another container name: %d %s", code, answer)
	}
	if code, answer := askProof(t, a, b, workload, "guest", "compose"); answer != "false" {
		t.Fatalf("the proof for another workload kind: %d %s", code, answer)
	}
	if code, answer := askProof(t, a, b, uuid.NewString(), "guest", "lxc"); answer == "true" {
		t.Fatalf("the proof for another workload ID: %d %s", code, answer)
	}
	fenceTo(t, a, workload)
	if code, answer := askProof(t, a, b, workload, "guest", "lxc"); answer != "false" {
		t.Fatalf("the proof for a workload that has moved away: %d %s", code, answer)
	}
}

// A new container's placement must carry an ID derived from the sender and
// the name, or one the sender proves it owns (provision.go,
// receivePlacement; profiles.go, verifyOrigin). B offers A the workload ID of
// C's container: first with no profile for it, then with a copied profile
// for it that B does not own. A refuses both and writes no profile.
func TestPlacementWithAForeignWorkloadIDIsRefused(t *testing.T) {
	a, b, c := threePaired(t)
	routeAll(a, b, c)
	python := filepath.Join(testutil.TempDir(t), "python3")
	must(t, os.WriteFile(python, []byte("#!/bin/sh\nexit 1\n"), 0o755))
	old := Python
	Python = python
	t.Cleanup(func() { Python = old })
	foreign := sourceWorkload(c.id.NodeID, "guest")
	fixture(t, c, a, foreign)
	must(t, os.Mkdir(c.s.ledger().Dir, 0o700))
	must(t, c.s.ledger().Adopt(foreign))
	place := func(id string) (int, string) {
		body, _ := json.Marshal(lxcPlacement{SourceName: "guest", ID: id, Name: "guest", Memory: 100, Archive: 100, Expanded: 100, Fields: map[string]string{}})
		return deliverMethod(a, "POST", b.id.NodeID, "placement", body, signAs(t, b, a, "POST", "placement", body))
	}
	const refusal = "source did not confirm ownership"
	if code, answer := place(foreign); code == http.StatusOK || !strings.Contains(answer, refusal) {
		t.Fatalf("C's workload ID offered by B, which has no profile for it: %d %s", code, answer)
	}
	must(t, os.Mkdir(b.s.ledger().Dir, 0o700))
	fixture(t, b, a, foreign)
	if code, answer := place(foreign); code == http.StatusOK || !strings.Contains(answer, refusal) {
		t.Fatalf("C's workload ID offered by B, which has a profile for it but does not own it: %d %s", code, answer)
	}
	if _, err := os.Stat(filepath.Join(a.s.Config.StateDir, "profiles.json")); !os.IsNotExist(err) {
		t.Fatalf("a refused placement wrote a profile: %v", err)
	}
	// B's own derived ID needs no proof: it gets past the check (and then
	// stops at the stand-in preparation helper).
	if code, answer := place(sourceWorkload(b.id.NodeID, "guest")); strings.Contains(answer, refusal) {
		t.Fatalf("B's own workload ID: %d %s", code, answer)
	}
}

// composeProfile writes n's move profile for Compose project web, naming
// other.
func composeProfile(t *testing.T, n, other testPeer, workload string) {
	t.Helper()
	pool := n.s.Config.PoolMountPath()
	p := Profile{ID: workload, Kind: "compose", Name: "web", Peers: []string{other.id.NodeID}, Data: filepath.Join(pool, "web", "data"), Definition: filepath.Join(pool, "web", "compose"), Template: filepath.Join(n.s.Config.StateDir, "templates", "web"),
		Guest: migration.Guest{Architecture: "amd64", RequiredCPU: []string{}, Memory: 100, Archive: 4096, Expanded: 4096, Network: "guestnet", Backing: "directory", Features: []string{}}}
	raw, _ := json.Marshal([]Profile{p})
	must(t, os.WriteFile(filepath.Join(n.s.Config.StateDir, "profiles.json"), raw, 0o600))
}

// A Compose project moves only when the destination prepared the same image
// and data layout as the source sent (move.go, the layout check in
// transfer): a different layout, and an empty one, are refused.
func TestComposeLayoutMustMatchTheSource(t *testing.T) {
	a, b := twoPaired(t)
	workload := uuid.NewString()
	composeProfile(t, b, a, workload)
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = fixtureTarget
		case "layout":
			*out.(*string) = "layout-on-b"
		}
		return nil
	}
	const refusal = "its images or its volume and bind folder mappings there differ from those on the source, or the source sent none"
	for _, sent := range []string{"layout-on-a", ""} {
		body := moveOffer(a, b, workload, "compose", sent)
		if code, answer := deliverMethod(b, "POST", a.id.NodeID, "preflight", body, signAs(t, a, b, "POST", "preflight", body)); code == http.StatusOK || !strings.Contains(answer, refusal) {
			t.Fatalf("preflight with layout %q against %q: %d %s", sent, "layout-on-b", code, answer)
		}
	}
	body := moveOffer(a, b, workload, "compose", "layout-on-b")
	if code, answer := deliverMethod(b, "POST", a.id.NodeID, "preflight", body, signAs(t, a, b, "POST", "preflight", body)); strings.Contains(answer, refusal) {
		t.Fatalf("preflight with the same layout: %d %s", code, answer)
	}
	// The destination's own layout must not be empty either.
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "target-check" {
			*out.(*migration.Target) = fixtureTarget
		}
		return nil
	}
	body = moveOffer(a, b, workload, "compose", "")
	if code, answer := deliverMethod(b, "POST", a.id.NodeID, "preflight", body, signAs(t, a, b, "POST", "preflight", body)); code == http.StatusOK || !strings.Contains(answer, refusal) {
		t.Fatalf("preflight with no layout on either side: %d %s", code, answer)
	}
}
