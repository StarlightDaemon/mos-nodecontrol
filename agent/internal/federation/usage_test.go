package federation

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/usage"
)

// Per-workload usage rides in the metrics answer (D-068), bounded and
// cleaned when it comes from a peer.
func TestWorkloadUsageRidesInMetrics(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a, b)
	half := 0.5
	mem := uint64(64 << 20)
	a.view.Usage = func() []usage.Workload {
		return []usage.Workload{{Kind: "lxc", Name: "guest", CPU: &half, Memory: &mem}, {Kind: "lxc", Name: "idle"}}
	}
	_, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics", nil)
	var n NodeMetrics
	if err := json.Unmarshal(body, &n); err != nil || len(n.Usage) != 2 || *n.Usage[0].CPU != 0.5 || n.Usage[1].Memory != nil {
		t.Fatalf("usage on /v1/metrics: %v %s", err, body)
	}
	row := rowFor(t, clusterOf(b, metrics.Fine, ""), a)
	if len(row.Usage) != 2 || row.Usage[0].Name != "guest" {
		t.Fatalf("cluster row: %+v", row.Usage)
	}
}

func TestPeerWorkloadUsageIsCleaned(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a)
	bad := -3.0
	answer := NodeMetrics{NodeID: b.id.NodeID, Epoch: "e1", Usage: []usage.Workload{{Kind: "vm", Name: "x"}, {Kind: "lxc", Name: "<b>"}, {Kind: "lxc", Name: "ok", CPU: &bad}}}
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(answer) })
	row := rowFor(t, clusterOf(a, metrics.Fine, ""), b)
	if len(row.Usage) != 1 || row.Usage[0].Name != "ok" || row.Usage[0].CPU != nil {
		t.Fatalf("kept: %+v", row.Usage)
	}
}
