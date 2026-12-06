package federation

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

func TestMetricsRouteListsSupportedMOS(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a, b)
	_, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics", nil)
	var n NodeMetrics
	if err := json.Unmarshal(body, &n); err != nil || !slices.Equal(n.SupportedMOS, mos.SupportedList()) {
		t.Fatalf("list on /v1/metrics: %v %s", err, body)
	}
	// Before the sampler exists the list is still part of the answer.
	a.view.Metrics = nil
	if got := a.view.localMetrics(metrics.Fine, 0, "", false, false); !slices.Equal(got.SupportedMOS, mos.SupportedList()) {
		t.Fatalf("without a sampler: %v", got.SupportedMOS)
	}
}

func TestPeerSupportedMOSIsScrubbed(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a)
	long := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		long = append(long, "0.6."+strings.Repeat("1", 1)+string(rune('a'+i%26)))
	}
	junk := []string{"0.6.3-stable", "<img src=x>", "", "-bad", strings.Repeat("9", 33), "has space", "a/b", "0.6.4-stable"}
	answer := NodeMetrics{NodeID: b.id.NodeID, Epoch: "e1", SupportedMOS: junk}
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(answer) })
	row := rowFor(t, clusterOf(a, metrics.Fine, ""), b)
	if !row.Reachable || !slices.Equal(row.SupportedMOS, []string{"0.6.3-stable", "0.6.4-stable"}) {
		t.Fatalf("junk kept: reachable %v list %q", row.Reachable, row.SupportedMOS)
	}
	// No more than 16 entries are kept.
	answer.SupportedMOS = long
	if row := rowFor(t, clusterOf(a, metrics.Fine, ""), b); len(row.SupportedMOS) != 16 {
		t.Fatalf("kept %d entries", len(row.SupportedMOS))
	}
	// A list with nothing usable counts as not reported.
	answer.SupportedMOS = []string{"<b>", ""}
	if row := rowFor(t, clusterOf(a, metrics.Fine, ""), b); row.SupportedMOS != nil {
		t.Fatalf("expected absent, got %q", row.SupportedMOS)
	}
}

func TestPeerWithoutListStaysWithout(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a)
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(NodeMetrics{NodeID: b.id.NodeID, PluginVersion: "0.9.14", Epoch: "e1"})
	})
	c := clusterOf(a, metrics.Fine, "")
	row := rowFor(t, c, b)
	raw, _ := json.Marshal(row)
	if !row.Reachable || row.SupportedMOS != nil || strings.Contains(string(raw), "supported_mos") {
		t.Fatalf("0.9.14 peer: %s", raw)
	}
}

func TestClusterAnswerCarriesListPerNode(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b")
	metered(t, nodes...)
	c := clusterOf(nodes[0], metrics.Fine, "")
	raw, _ := json.Marshal(c)
	if len(c.Nodes) != 2 || strings.Count(string(raw), `"supported_mos"`) != 2 {
		t.Fatalf("lists in the cluster answer: %s", raw)
	}
	for _, n := range c.Nodes {
		if !slices.Equal(n.SupportedMOS, mos.SupportedList()) {
			t.Fatalf("%s: %v", n.Hostname, n.SupportedMOS)
		}
	}
}
