package control

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func mappedHost(t *testing.T, n testPeer, name string, idx, tag, mtu int, owner bool) {
	t.Helper()
	fields := maps.Clone(guestFields)
	fields["lxc.net.0.link"] = name
	var configs map[string]string
	var names []string
	if owner {
		configs = map[string]string{"guest": guestConfig(fields)}
		names = []string{"guest"}
	}
	planHost(t, n, "4000000", nil, configs, names)
	if owner {
		usesMemory(t, n, 16)
	}
	fakeBridge(t, n.s, name, idx, tag, mtu)
	native := againRuntime(n)
	n.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if err := native(r, op, g, out); err != nil {
			return err
		}
		if op == "target-check" {
			out.(*migration.Target).Networks = []string{name}
		}
		return nil
	}
}

func networkPeers(t *testing.T) (testPeer, testPeer, testPeer, Command) {
	t.Helper()
	a, b, c := againHosts(t)
	mappedHost(t, a, "br0", 10, 42, 1500, true)
	mappedHost(t, b, "br9", 20, 42, 1500, false)
	approveBridge(t, a.s, "br0", "office")
	approveBridge(t, b.s, "br9", "office")
	return a, b, c, Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, RequestedBy: "admin"}
}

func checkNetwork(t *testing.T, n testPeer, name string) {
	t.Helper()
	p := savedGuest(t, n)
	raw, err := os.ReadFile(filepath.Join(n.s.Config.StateDir, "fake-container.json"))
	must(t, err)
	var fields map[string]string
	must(t, json.Unmarshal(raw, &fields))
	want := maps.Clone(guestFields)
	want["lxc.net.0.link"] = name
	if !maps.Equal(want, fields) || p.Guest.Network != name || p.Segment == nil || p.Segment.Label != "office" || p.Segment.VLAN != 42 {
		t.Fatal("wrong local network or changed guest identity")
	}
}

func TestNetworkMappedRoundTrip(t *testing.T) {
	a, b, c, q := networkPeers(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	for _, step := range []struct {
		from, to testPeer
		src, dst string
	}{{a, b, "br0", "br9"}, {b, a, "br9", "br0"}} {
		q.Node, q.Destination = step.from.id.NodeID, step.to.id.NodeID
		p, err := runReviewTask(t, step.from, "admin", q)
		must(t, err)
		if !p.Ready || !id(p.ReviewID) || p.Network == nil || p.Network.Source != step.src || p.Network.Destination != step.dst {
			t.Fatalf("missing mapped plan %v: %s, %+v", p.Ready, p.Blocked, p.Checks)
		}
		raw, _ := json.Marshal(p)
		for _, private := range []string{"eth10", "eth20", "02:00:00:01", "identity", "fingerprint", "network-segments.json"} {
			if strings.Contains(string(raw), private) {
				t.Fatal("private network details in plan")
			}
		}
		move := q
		move.Operation, move.ReviewID, move.Memory, move.Archive, move.Expanded = "auto-move", p.ReviewID, *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB
		_, err = runReviewTask(t, step.from, "admin", move)
		must(t, err)
		onlyOwner(t, uid, step.to, a, b, c)
		checkNetwork(t, step.to, step.dst)
		rows, err := step.to.s.bridgeChoices()
		must(t, err)
		row := rows[0]
		if !row.Pinned || row.Profiles != 1 {
			t.Fatal("missing pinned profile")
		}
		if err := step.to.s.changeBridge(&bridgeChange{Name: row.Name, Revision: row.Revision, Remove: true, Confirm: true}); err == nil {
			t.Fatal("removed a label required for recovery")
		}
		if step.from.id.NodeID == a.id.NodeID {
			mappedHost(t, a, "br0", 10, 42, 1500, false)
			mappedHost(t, b, "br9", 20, 42, 1500, true)
		}
	}
}

func TestNetworkExistingProfileNeedsPreparationAndRestoredApproval(t *testing.T) {
	a, b, c := againHosts(t)
	advancedMove(t, a, b, 256, 1024, 2048)
	uid := sourceWorkload(a.id.NodeID, "guest")
	mappedHost(t, b, "br0", 10, 42, 1500, true)
	mappedHost(t, a, "br0", 20, 42, 1500, false)
	approveBridge(t, a.s, "br0", "office")
	approveBridge(t, b.s, "br0", "office")
	if err := b.s.checkSourceNetwork(savedGuest(t, b)); !errors.Is(err, errProfileNetwork) {
		t.Fatal("legacy profile silently used a new label")
	}
	advancedMove(t, b, a, 256, 1024, 2048)
	onlyOwner(t, uid, a, a, b, c)
	checkNetwork(t, a, "br0")
	for _, n := range []testPeer{a, b} {
		p := savedGuest(t, n)
		if p.Segment == nil {
			t.Fatal("label missing after re-preparation")
		}
		path := filepath.Join(n.s.Config.StateDir, segmentsFile)
		must(t, os.Rename(path, path+".old"))
		if err := n.s.checkSourceNetwork(p); !errors.Is(err, errProfileNetwork) {
			t.Fatal("missing approval allowed same-name fallback")
		}
		rows, err := n.s.bridgeChoices()
		must(t, err)
		if !rows[0].Pinned || rows[0].Verified || rows[0].Approved.Label != "office" {
			t.Fatal("no way to verify restored profile")
		}
		approveBridge(t, n.s, "br0", "office")
		must(t, n.s.checkSourceNetwork(p))
	}
}

func TestNetworkWireKeepsLegacyAndLabelledRoutesSeparate(t *testing.T) {
	a, b, _, q := networkPeers(t)
	seg := &networkSegment{"office", 1500, 42}
	for _, path := range []string{"preflight", "prepare", "plan-placement", "commit", "placement", "plan-facts"} {
		var request any = offer{Segment: seg}
		switch path {
		case "placement":
			request = lxcPlacement{Segment: seg}
		case "plan-facts":
			request = planAsk{Segment: seg}
		}
		mapped := networkPath(path, request)
		if mapped != "network-"+path || !signedOnly[mapped] {
			t.Fatal("labels require a new signed route", path)
		}
	}
	ask := planAsk{Kind: "lxc", Name: q.Name}
	ask.Guest.Kind, ask.Guest.Name, ask.Guest.Network = "lxc", q.Name, "br0"
	var f planFacts
	if err := a.s.rpc(context.Background(), b.id.NodeID, "network-plan-facts", ask, &f); err == nil {
		t.Fatal("accepted unlabelled request on network path")
	}
	ask.Segment = seg
	raw, err := json.Marshal(ask)
	must(t, err)
	const legacy = "plan-facts"
	if code, _ := deliverMethod(b, "POST", a.id.NodeID, legacy, raw, signAs(t, a, b, "POST", legacy, raw)); code != 409 {
		t.Fatal("accepted labelled request on old path", code)
	}
	original := a.s.mappingRevision("lxc", "br0")
	fakeBridge(t, a.s, "br2", 30, 0, 1500)
	approveBridge(t, a.s, "br2", "separate")
	if original == "" || original != a.s.mappingRevision("lxc", "br0") {
		t.Fatal("unrelated bridge changed review")
	}
	approveBridge(t, a.s, "br0", "office")
	if original == a.s.mappingRevision("lxc", "br0") {
		t.Fatal("reapproval kept stale review")
	}
}

func TestNetworkReviewRefusesChangedDestination(t *testing.T) {
	a, b, _, q := networkPeers(t)
	move := confirmReview(t, a, "admin", q)
	testutil.WriteFile(t, filepath.Join(b.s.plan.net, "eth20/mtu"), "9000")
	_, err := runReviewTask(t, a, "admin", move)
	if !errors.Is(err, errPlanChanged) {
		t.Fatalf("changed uplink: %v", err)
	}
	for _, n := range []testPeer{a, b} {
		profiles, err := n.s.profiles()
		must(t, err)
		if len(profiles) != 0 {
			t.Fatal("preparation started despite changed network")
		}
	}
}

func TestNetworkNoFallbackOrRemoteBridgeSelection(t *testing.T) {
	a, b, _, q := networkPeers(t)
	// Even a live bridge with the same name cannot silently replace a label.
	fakeBridge(t, b.s, "br0", 30, 42, 1500)
	approveBridge(t, b.s, "br9", "other")
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || !strings.Contains(p.Blocked, "same network label") {
		t.Fatal("label ignored", p.Blocked)
	}
	approveBridge(t, b.s, "br0", "office")
	if _, err = b.s.destinationNetwork("br0", nil); err == nil {
		t.Fatal("labelled destination allowed unlabelled source")
	}
	for _, seg := range []networkSegment{{"office", 1400, 42}, {"office", 1500, 0}, {"office", 1500, 41}, {"../else", 1500, 42}, {"office", 0, 42}} {
		if _, err = b.s.destinationNetwork("br0", &seg); err == nil {
			t.Fatal("changed segment accepted")
		}
	}
	if _, err = a.s.sourceSegment("br0", "macvlan"); !errors.Is(err, errSegmentType) {
		t.Fatal("macvlan remapped")
	}
	route := &networkSegment{"office", 1500, 42}
	placement := lxcPlacement{Fields: maps.Clone(guestFields), Segment: route}
	placement.Fields["lxc.net.0.type"] = "macvlan"
	if err = b.s.resolvePlacement(&placement, nil); !errors.Is(err, errSegmentType) {
		t.Fatal("remote macvlan remapped")
	}
	placement.Fields["lxc.net.0.type"] = "veth"
	placement.MappingRevision = "stale"
	if err = b.s.resolvePlacement(&placement, nil); !errors.Is(err, errMappingChanged) {
		t.Fatal("stale reviewed mapping used")
	}
	ask := planAsk{Segment: route}
	ask.Guest.Network = "br0"
	if networkAnswer(ask, planFacts{}) == nil {
		t.Fatal("peer silently ignored network mapping")
	}
}

func TestNetworkRecheckAtFenceAndRecovery(t *testing.T) {
	for _, stage := range []string{"source", "destination"} {
		t.Run(stage, func(t *testing.T) {
			a, b, c, q := networkPeers(t)
			ctx := context.Background()
			uid := sourceWorkload(a.id.NodeID, "guest")
			q.Operation, q.Memory, q.Archive, q.Expanded = "prepare-lxc", 256, 1024, 2048
			progress := func(int, string) error { return nil }
			must(t, a.s.prepareLXC(ctx, q, progress))
			path := filepath.Join(a.s.plan.net, "eth10/carrier")
			if stage == "source" {
				native := b.s.native
				b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
					if op == "target-check" {
						if err := os.WriteFile(path, []byte("0"), 0600); err != nil {
							return err
						}
					}
					return native(r, op, g, out)
				}
			} else {
				path = filepath.Join(b.s.plan.net, "eth20/carrier")
				progress = func(pct int, _ string) error {
					if pct == 85 {
						return os.WriteFile(path, []byte("0"), 0600)
					}
					return nil
				}
			}
			err := a.s.move(ctx, uid, b.id.NodeID, uuid.NewString(), progress)
			if err == nil || !strings.Contains(err.Error(), "uplink changed") {
				t.Fatalf("missing network refusal: %v", err)
			}
			if stage == "source" {
				onlyOwner(t, uid, a, a, b, c)
				checkNetwork(t, a, "br0")
				return
			}
			for _, n := range []testPeer{a, b, c} {
				if n.s.ledger().MayStart(uid) {
					t.Fatal("start allowed after transfer despite missing carrier")
				}
			}
			phase, _, prior, err := a.s.ledger().Status(uid)
			must(t, err)
			if phase != "relinquished" {
				t.Fatal(phase)
			}
			testutil.WriteFile(t, path, "1")
			must(t, a.s.moveFor(ctx, uid, b.id.NodeID, uuid.NewString(), moveExpectation{resume: prior.Transaction}, func(int, string) error { return nil }))
			onlyOwner(t, uid, b, a, b, c)
			checkNetwork(t, b, "br9")
		})
	}
}
