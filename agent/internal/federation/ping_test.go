package federation

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

type countingConn struct {
	net.Conn
	sent, received *atomic.Int64
}

func (c countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.sent.Add(int64(n))
	return n, err
}
func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.received.Add(int64(n))
	return n, err
}

func liveness(t *testing.T, n *lanNode) map[string]Liveness {
	t.Helper()
	results, err := n.view.PingPeers(bg)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Liveness{}
	for _, r := range results {
		out[r.NodeID] = r
	}
	return out
}

// One round asks every paired server once and says who answered and who
// sends notices itself. A server that is off simply does not answer.
func TestPingPeers(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b", "nas-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	b.view.Alerting = func() bool { return true }
	got := liveness(t, a)
	if len(got) != 2 || !got[b.id.NodeID].OK || !got[b.id.NodeID].Alerts || !got[c.id.NodeID].OK || got[c.id.NodeID].Alerts ||
		got[b.id.NodeID].Fingerprint != b.id.Fingerprint {
		t.Fatalf("all up: %+v", got)
	}
	c.stop()
	got = liveness(t, a)
	if !got[b.id.NodeID].OK || got[c.id.NodeID].OK || got[c.id.NodeID].Alerts {
		t.Fatalf("one down: %+v", got)
	}
	// A server that is not paired has no such route.
	stranger := newLANNode(t, l, "nas-x", 9).start()
	if status, _ := rawCall(t, stranger, a, http.MethodGet, "/v1/ping", nil); status != http.StatusForbidden {
		t.Fatalf("an unpaired server was answered %d", status)
	}
	// The answer for another node ID does not count as this server being up.
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pingAnswer{NodeID: a.id.NodeID, Alerts: true})
	})
	if got := liveness(t, a); got[b.id.NodeID].OK || got[b.id.NodeID].Alerts {
		t.Fatalf("an answer for another node ID was taken: %+v", got[b.id.NodeID])
	}
}

// A paired server on 0.9.14 has no /v1/ping. It still counts as running: it
// is asked for /v1/node from then on, and never counts as a sender.
func TestPingAnOlderServer(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	b.stop()
	var asked []string
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.URL.Path == "/v1/node" {
			_ = json.NewEncoder(w).Encode(Node{NodeID: b.id.NodeID, Hostname: "nas-b", Status: "ok"})
			return
		}
		http.NotFound(w, r)
	})
	for round := 0; round < 3; round++ {
		if got := liveness(t, a)[b.id.NodeID]; !got.OK || got.Alerts {
			t.Fatalf("round %d: %+v", round, got)
		}
	}
	if len(asked) != 3 || asked[0] != "/v1/ping" || asked[1] != "/v1/node" || asked[2] != "/v1/node" {
		t.Fatalf("asked: %v", asked)
	}
}

// The cost of the check that runs once a minute while "tell me when a
// paired server goes offline" is on: one short TLS connection per paired
// server. The numbers are logged for docs/ALERTS.md and bounded here.
func TestPingCost(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b", "nas-c")
	a := nodes[0]
	var sent, received atomic.Int64
	plain := a.view.dial
	a.view.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := plain(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return countingConn{c, &sent, &received}, nil
	}
	liveness(t, a) // the first round also learns the peers' names
	sent.Store(0)
	received.Store(0)
	dials := l.dials.Load()
	const rounds = 20
	start := time.Now()
	for i := 0; i < rounds; i++ {
		if got := liveness(t, a); len(got) != 2 {
			t.Fatal("a round lost a server")
		}
	}
	perRound := time.Since(start) / rounds
	out, in, conns := sent.Load()/rounds, received.Load()/rounds, (l.dials.Load()-dials)/rounds
	t.Logf("one round on a three-server cluster: %d connections, %d bytes sent, %d bytes received, %s of wall time in this test", conns, out, in, perRound)
	if conns != 2 || out+in > 12_000 {
		t.Fatalf("a round costs %d connections and %d bytes", conns, out+in)
	}
}
