package control

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// One placement read observes every linked server once, not once per
// server, and a server that is off (it holds the observation up until its
// share of the time runs out, as a powered-off server does) still leaves
// time to ask the others for their tags (CANDFIX round 2, R-03). Only the
// network's observation is replaced; AwayFrom is the agent's own.
func TestPlacementObservesEveryServerOnce(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, a, c)
	routeAll(a, b, c)
	desk, _ := adminDesk(t, b)
	if r := desk(desktopRequest{Action: "tags-set", Tags: []string{"gpu"}}); r.Code != 200 {
		t.Fatalf("tags-set: %s", r.Body)
	}
	var calls atomic.Int32
	a.s.Away = AwayFrom(func(ctx context.Context) ([]federation.Observation, error) {
		calls.Add(1)
		peers, err := federation.Peers(a.s.Config.StateDir)
		if err != nil {
			return nil, err
		}
		<-ctx.Done() // c does not answer: the observation waits for it
		var out []federation.Observation
		for _, p := range peers {
			o := federation.Observation{Peer: p}
			if p.NodeID == b.id.NodeID {
				now := time.Now()
				o.Reachable, o.LastSeen = true, &now
			}
			out = append(out, o)
		}
		return out, nil
	})
	for read := 1; read <= 2; read++ {
		start := time.Now()
		rec := httptest.NewRecorder()
		a.s.ServePlacement(rec, httptest.NewRequest("GET", "/placement", nil))
		var view PlacementView
		must(t, json.Unmarshal(rec.Body.Bytes(), &view))
		if got := calls.Load(); got != int32(read) {
			t.Fatalf("read %d observed %d times in all", read, got)
		}
		if strings.Join(view.Servers[b.id.NodeID], ",") != "gpu" {
			t.Fatalf("read %d: the server that answers was not asked in time: %s", read, rec.Body)
		}
		if tags, ok := view.Servers[c.id.NodeID]; !ok || tags != nil {
			t.Fatalf("read %d: the server that is off was not marked not reported: %s", read, rec.Body)
		}
		if took := time.Since(start); took > 3500*time.Millisecond {
			t.Fatalf("read %d took %v", read, took)
		}
	}
}
