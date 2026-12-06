package federation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

// The liveness check behind alerts (D-030, docs/ALERTS.md): a server that
// has "tell me when a paired server goes offline" turned on asks each paired
// server once a minute whether it is there. Nothing here runs unless the
// agent calls PingPeers.

// Liveness is the result of one check of one paired server.
type Liveness struct {
	Fingerprint string `json:"fingerprint"`
	NodeID      string `json:"node_id"`
	Hostname    string `json:"hostname"`
	OK          bool   `json:"ok"`
	// Alerts: the server said that it sends notices about other servers.
	Alerts bool `json:"alerts"`
}

type pingAnswer struct {
	NodeID string `json:"node_id"`
	Alerts bool   `json:"alerts"`
}

// pingState remembers which paired servers have no /v1/ping route (0.9.14
// and older), so they are asked for /v1/node instead, and looked at again
// once an hour in case they were updated.
type pingState struct {
	mu  sync.Mutex
	old map[string]time.Time
}

const pingRetryNew = time.Hour

// handlePing serves GET /v1/ping to enrolled servers: the smallest answer
// that proves this server is running, plus whether it sends notices about
// other servers, so that only one server announces each change.
func (o *Overview) handlePing(w http.ResponseWriter, r *http.Request) {
	n := o.report()
	if n.NodeID == nil {
		http.Error(w, "identity unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pingAnswer{NodeID: *n.NodeID, Alerts: o.Alerting != nil && o.Alerting()})
}

// PingPeers checks every paired server once, all at the same time, and
// returns one result per server in the registry.
func (o *Overview) PingPeers(ctx context.Context) ([]Liveness, error) {
	peers, err := Peers(o.dir)
	if err != nil {
		return nil, err
	}
	out := make([]Liveness, 0, len(peers))
	for _, p := range peers {
		out = append(out, Liveness{Fingerprint: p.Fingerprint, NodeID: p.NodeID})
	}
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := peers[out[i].Fingerprint]
			out[i].OK, out[i].Alerts = o.ping(ctx, p)
			out[i].Hostname = o.hostname(p)
		}()
	}
	wg.Wait()
	// Forget servers that are no longer paired.
	o.pings.mu.Lock()
	for pin := range o.pings.old {
		if _, ok := peers[pin]; !ok {
			delete(o.pings.old, pin)
		}
	}
	o.pings.mu.Unlock()
	return out, nil
}

func (o *Overview) ping(ctx context.Context, p Peer) (ok, alerts bool) {
	o.pings.mu.Lock()
	since, old := o.pings.old[p.Fingerprint]
	o.pings.mu.Unlock()
	one, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if old && time.Since(since) < pingRetryNew {
		_, err := o.fetch(one, p)
		return err == nil, false
	}
	client, err := o.peerClient(p)
	if err != nil {
		return false, false
	}
	req, err := http.NewRequestWithContext(one, http.MethodGet, "https://"+p.Endpoint+"/v1/ping", nil)
	if err != nil {
		return false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		// An older version: it is there, it just cannot say so this way.
		o.pings.mu.Lock()
		if o.pings.old == nil {
			o.pings.old = map[string]time.Time{}
		}
		o.pings.old[p.Fingerprint] = time.Now()
		o.pings.mu.Unlock()
		return true, false
	}
	var a pingAnswer
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 512)).Decode(&a) != nil || a.NodeID != p.NodeID {
		return false, false
	}
	o.pings.mu.Lock()
	delete(o.pings.old, p.Fingerprint)
	o.pings.mu.Unlock()
	return true, a.Alerts
}
