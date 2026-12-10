package agent

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// With the agent in two halves (the default), a placement read while one
// linked server is powered off still reports the server that answers; the
// one that is off reads "not reported" and so never meets a rule (CANDFIX
// round 3, R-03). Everything runs through the real network process.
func TestSplitPlacementWithOneServerOff(t *testing.T) {
	lan := newMemLAN()
	a, b, c := startSplit(t, lan, 7), startSplit(t, lan, 8), startSplit(t, lan, 9)
	pairSplit(t, a, b)
	pairSplit(t, a, c)
	bID, cID := nodeID(t, b.cfg), nodeID(t, c.cfg)
	waitFor(t, "both linked servers answering", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/federation", nil)
		var rows []federation.Observation
		if err != nil || json.Unmarshal(raw, &rows) != nil || len(rows) != 2 {
			return false
		}
		return rows[0].Reachable && rows[1].Reachable
	})
	read := func() (control.PlacementView, time.Duration) {
		t.Helper()
		began := time.Now()
		raw, err := local(t, a.cfg, http.MethodGet, "/placement", nil)
		took := time.Since(began)
		var v control.PlacementView
		if err != nil || json.Unmarshal(raw, &v) != nil {
			t.Fatalf("placement: %v %s", err, raw)
		}
		return v, took
	}
	if v, _ := read(); v.Servers[bID] == nil || v.Servers[cID] == nil {
		t.Fatalf("with both answering: %+v", v.Servers)
	}
	lan.silence(c.endpoint(), true)
	// The first reads may still see c's last answer as fresh; within a
	// minute of its last answer it counts as away.
	for i := range 3 {
		v, took := read()
		if v.Servers[bID] == nil {
			t.Fatalf("read %d: the server that answers reads not reported while another is off: %+v", i, v.Servers)
		}
		if tags, ok := v.Servers[cID]; !ok || tags != nil {
			t.Fatalf("read %d: the server that is off is reported: %+v", i, v.Servers)
		}
		if took > 3500*time.Millisecond {
			t.Fatalf("read %d took %v", i, took)
		}
	}
}
