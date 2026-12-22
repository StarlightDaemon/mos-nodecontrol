package control

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

func TestPlacementShortRequestReservesTimeForTags(t *testing.T) {
	a := newPeer(t, 1)
	parent, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	end, _ := parent.Deadline()
	var observed bool
	a.s.Away = func(ctx context.Context) (map[string]time.Duration, error) {
		observed = true
		d, ok := ctx.Deadline()
		if !ok || !d.Before(end) || end.Sub(d) > time.Second/2 {
			t.Fatal("observation consumed the caller's deadline or had no time limit")
		}
		return nil, nil
	}
	rec := httptest.NewRecorder()
	a.s.ServePlacement(rec, httptest.NewRequestWithContext(parent, "GET", "/placement", nil))
	if rec.Code != 200 || !observed {
		t.Fatal("missing placement observation")
	}
}

func TestPlacementObservationDeadline(t *testing.T) {
	now := time.Unix(123, 0)
	for _, left := range []time.Duration{3 * time.Second, time.Second, 11 * time.Millisecond, time.Nanosecond, 0, -time.Second} {
		end := now.Add(left)
		got := observationEnd(now, end)
		if left <= 0 && !got.Equal(end) || left > 0 && got.Sub(now) != left/2 {
			t.Fatalf("unexpected observation budget for %v", left)
		}
	}
}

// Trigger expiry inside the observation. This exercises a real signed
// request after the child context ends without relying on scheduler
// latency or spending half the test waiting for a wall clock.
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
	var expire context.CancelFunc
	a.s.Away = AwayFrom(func(ctx context.Context) ([]federation.Observation, error) {
		calls.Add(1)
		peers, err := federation.Peers(a.s.Config.StateDir)
		if err != nil {
			return nil, err
		}
		expire()
		<-ctx.Done()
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
	peers, err := federation.Peers(a.s.Config.StateDir)
	must(t, err)
	for read := 1; read <= 2; read++ {
		request, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		seen, stop := context.WithCancel(request)
		expire = stop
		servers := a.s.placementServers(request, seen, peers)
		stop()
		cancel()
		if got := calls.Load(); got != int32(read) {
			t.Fatalf("read %d observed %d times in all", read, got)
		}
		if strings.Join(servers[b.id.NodeID], ",") != "gpu" {
			t.Fatalf("read %d: the responding server did not report its tags", read)
		}
		if tags, ok := servers[c.id.NodeID]; !ok || tags != nil {
			t.Fatalf("read %d: missing offline peer", read)
		}
	}
}

func TestPlacementDoesNotPublishALateAnswer(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	routeAll(a, b)
	peers, err := federation.Peers(a.s.Config.StateDir)
	must(t, err)
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	route := a.s.clientFor
	var answered atomic.Bool
	a.s.clientFor = func(id string) (*http.Client, string, error) {
		client, base, err := route(id)
		if err != nil {
			return nil, "", err
		}
		original := client.Transport
		client.Transport = relayFunc(func(req *http.Request) (*http.Response, error) {
			// A peer reply can arrive while the local caller disconnects.
			resp, err := original.RoundTrip(req.Clone(context.WithoutCancel(req.Context())))
			if err == nil && resp.StatusCode == http.StatusOK && resp.Header.Get(AnswerHeader) != "" {
				answered.Store(true)
				cancel()
			}
			return resp, err
		})
		return client, base, nil
	}
	servers := a.s.placementServers(request, request, peers)
	if tags, ok := servers[b.id.NodeID]; !answered.Load() || !ok || tags != nil {
		t.Fatal("expected a signed response discarded after cancellation")
	}
}

func TestPlacementSkipsUnconfirmedAndCancelledPeers(t *testing.T) {
	peers := map[string]federation.Peer{"one": {NodeID: "one"}}
	for _, kind := range []string{"unknown", "future", "offline", "error", "cancelled", "during observation"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			s := &Service{}
			s.clientFor = func(string) (*http.Client, string, error) {
				calls.Add(1)
				return nil, "", context.Canceled
			}
			s.Away = func(context.Context) (map[string]time.Duration, error) {
				found := map[string]time.Duration{"one": 0}
				switch kind {
				case "unknown":
					return nil, nil
				case "future":
					found["one"] = -time.Second
				case "offline":
					found["one"] = time.Minute
				case "error":
					return found, context.DeadlineExceeded
				case "cancelled":
					t.Fatal("observation after cancellation")
				case "during observation":
					cancel()
				}
				return found, nil
			}
			if kind == "cancelled" {
				cancel()
			}
			got := s.placementServers(ctx, ctx, peers)
			if tags, ok := got["one"]; !ok || tags != nil || calls.Load() != 0 {
				t.Fatal("asked or reported an unconfirmed peer")
			}
		})
	}
}
