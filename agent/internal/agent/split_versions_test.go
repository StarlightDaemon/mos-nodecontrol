package agent

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// With the agent in two halves, the main half builds the metrics answer and
// the network half relays it, so the supported-MOS list must survive both
// the helper's JSON and the trip to a paired server.
func TestSplitVersionsListArrivesBothWays(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 7), startSplit(t, lan, 8)
	pairSplit(t, a, b)
	want := mos.SupportedList()
	if len(want) == 0 {
		t.Fatal("this build lists no supported MOS versions")
	}
	waitFor(t, "both servers with their supported-MOS lists", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/metrics/cluster", nil)
		var m federation.ClusterMetrics
		if err != nil || json.Unmarshal(raw, &m) != nil || len(m.Nodes) != 2 {
			return false
		}
		for _, n := range m.Nodes {
			if !n.Reachable || !slices.Equal(n.SupportedMOS, want) {
				return false
			}
		}
		return true
	})
	raw, err := local(t, a.cfg, http.MethodGet, "/metrics/local", nil)
	var one federation.NodeMetrics
	if err != nil || json.Unmarshal(raw, &one) != nil || !slices.Equal(one.SupportedMOS, want) {
		t.Fatalf("local answer: %v %s", err, raw)
	}
}
