package federation

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// A paired server's answers to /v1/node, /v1/activity and /v1/storage must
// name the server that was asked: B, behind its own pinned key, answers in
// C's name, and A takes none of it. In B's own name the same answers pass
// that check.
func TestPeerAnswersNamingAnotherNodeAreRefused(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b", "nas-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	var mu sync.Mutex
	named := c.id.NodeID
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		id := named
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"node_id": id, "hostname": "nas-b"})
	})
	peer, ok := a.peers()[b.id.Fingerprint]
	if !ok {
		t.Fatal("B is not linked on A")
	}
	ctx := context.Background()
	check := func(mismatch bool) {
		t.Helper()
		answers := map[string]error{}
		_, answers["node"] = a.view.fetch(ctx, peer)
		_, answers["activity"] = a.view.fetchActivity(ctx, peer, "", 0)
		_, answers["storage"] = a.view.fetchStorage(ctx, peer)
		for route, err := range answers {
			refused := err != nil && strings.Contains(err.Error(), "identity mismatch")
			if refused != mismatch {
				t.Errorf("/v1/%s answer naming %s: %v", route, named, err)
			}
		}
	}
	check(true)
	mu.Lock()
	named = b.id.NodeID
	mu.Unlock()
	check(false)
}
