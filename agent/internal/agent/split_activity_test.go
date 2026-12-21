package agent

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

func clusterActivity(t *testing.T, cfg *config.Config, scope string) federation.ClusterActivity {
	t.Helper()
	raw, err := local(t, cfg, http.MethodGet, "/activity/"+scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	var all federation.ClusterActivity
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return all
}

func recorded(row federation.NodeActivity) string {
	var out []string
	for _, e := range row.Entries {
		out = append(out, e.Kind+":"+e.Actor+":"+e.Detail)
	}
	return strings.Join(out, " ")
}

// With the agent in two halves, the activity record is kept by the main
// half: pairing entries arrive from the network half through the helper,
// the server-added and lock entries are the main half's own, and one
// server's page reads the other's record over the LAN.
func TestSplitActivityTimeline(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "lock"}); err != nil {
		t.Fatal(err)
	}
	idA, _ := identity.Existing(a.cfg.StateDir)
	idB, _ := identity.Existing(b.cfg.StateDir)
	var all federation.ClusterActivity
	row := func(id string) federation.NodeActivity {
		for _, r := range all.Nodes {
			if r.NodeID == id {
				return r
			}
		}
		return federation.NodeActivity{}
	}
	waitFor(t, "both records on one timeline", func() bool {
		all = clusterActivity(t, a.cfg, "cluster")
		return len(all.Nodes) == 2 && strings.Contains(recorded(row(idB.NodeID)), "pairing-locked") &&
			strings.Contains(recorded(row(idA.NodeID)), "peer-added") && strings.Contains(recorded(row(idB.NodeID)), "pairing-approved")
	})
	mine, theirs := row(idA.NodeID), row(idB.NodeID)
	if !mine.Local || recorded(mine) != "pairing-unlocked:administrator: pairing-requested:administrator: peer-added:server:paired" {
		t.Fatalf("requester's record: %s", recorded(mine))
	}
	if theirs.Local || !theirs.Reachable || !theirs.Supported || recorded(theirs) != "pairing-unlocked:administrator: peer-added:server:paired pairing-approved:administrator: pairing-locked:administrator:" {
		t.Fatalf("approver's record: %s", recorded(theirs))
	}
	for _, e := range theirs.Entries {
		if e.Kind != audit.PairingLocked && e.Kind != audit.PairingUnlocked && e.Subject != idA.Fingerprint {
			t.Fatalf("entry about %q, want the requester's fingerprint", e.Subject)
		}
	}
	// The local scope is this server alone, and a cursor returns only news.
	only := clusterActivity(t, a.cfg, "local")
	if len(only.Nodes) != 1 || !only.Nodes[0].Local {
		t.Fatalf("local scope: %+v", only.Nodes)
	}
	raw, err := local(t, a.cfg, http.MethodGet, "/activity/cluster?since="+all.Cursor, nil)
	var next federation.ClusterActivity
	if err != nil || json.Unmarshal(raw, &next) != nil {
		t.Fatal(err)
	}
	for _, r := range next.Nodes {
		if r.Full || len(r.Entries) != 0 {
			t.Fatalf("expected nothing new from %s: %+v", r.NodeID, r.Entries)
		}
	}
}

// A single-process agent keeps the same record.
func TestActivityRecordSingleProcess(t *testing.T) {
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if _, err := local(t, cfg, http.MethodPost, "/pair", map[string]string{"action": "lock"}); err != nil {
		t.Fatal(err)
	}
	if _, err := local(t, cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	all := clusterActivity(t, cfg, "cluster")
	if len(all.Nodes) != 1 || recorded(all.Nodes[0]) != "pairing-locked:administrator: pairing-unlocked:administrator:" || all.Nodes[0].Persistent {
		t.Fatalf("record: %+v", all.Nodes)
	}
}
