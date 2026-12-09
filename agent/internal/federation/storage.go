package federation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

// Storage health (docs/FUTURE-FEATURES.md F-06, DECISIONS D-063). Each
// server reads what MOS already knows about its own disks and parity
// (package storage); paired servers read each other's answer over
// GET /v1/storage, only while a page or the console asks.

// NodeStorage is one server's storage report.
type NodeStorage struct {
	NodeID    string `json:"node_id"`
	Hostname  string `json:"hostname,omitempty"`
	Local     bool   `json:"local,omitempty"`
	Reachable bool   `json:"reachable"`
	// Supported is false for a paired server whose version has no report.
	Supported bool `json:"supported"`
	storage.Answer
}

// ClusterStorage is the answer to the local socket.
type ClusterStorage struct {
	ObservedAt int64         `json:"observed_at"`
	Nodes      []NodeStorage `json:"nodes"`
}

var errNoStorage = errors.New("the paired server has no storage report")

func emptyStorage() storage.Answer {
	return storage.Answer{SMART: "none", Disks: []storage.Disk{}, Pools: []storage.Pool{}, History: "none"}
}

// handleStorage answers GET /v1/storage for an enrolled peer.
func (o *Overview) handleStorage(w http.ResponseWriter, r *http.Request) {
	node, ready := o.local(r.Context())
	if !ready {
		http.Error(w, "identity unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(NodeStorage{NodeID: node.NodeID, Hostname: node.Hostname, Reachable: true, Supported: true, Answer: o.Storage()})
}

func (o *Overview) fetchStorage(ctx context.Context, p Peer) (*NodeStorage, error) {
	c, err := o.tls(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+p.Endpoint+"/v1/storage", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoStorage // a version from before the report
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("peer storage unavailable")
	}
	var n NodeStorage
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 256<<10)).Decode(&n); err != nil {
		return nil, err
	}
	if n.NodeID != p.NodeID {
		return nil, errors.New("storage identity mismatch")
	}
	if !cleanHostname(n.Hostname) {
		n.Hostname = ""
	}
	n.Answer = storage.Clean(n.Answer)
	n.Local, n.Reachable, n.Supported = false, true, true
	return &n, nil
}

// ClusterStorage asks this server and every paired server. Nothing is
// cached: each server's own answer changes only every half hour.
func (o *Overview) ClusterStorage(parent context.Context, localOnly bool) ClusterStorage {
	out := ClusterStorage{ObservedAt: time.Now().Unix(), Nodes: []NodeStorage{}}
	node, ready := o.local(parent)
	out.Nodes = append(out.Nodes, NodeStorage{NodeID: node.NodeID, Hostname: node.Hostname, Local: true, Reachable: true, Supported: true, Answer: o.Storage()})
	if !ready || localOnly {
		return out
	}
	all, _ := Peers(o.dir)
	peers := make([]Peer, 0, len(all))
	for _, p := range all {
		peers = append(peers, p)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	rows := make([]NodeStorage, len(peers))
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i] = NodeStorage{NodeID: p.NodeID, Hostname: o.hostname(p), Answer: emptyStorage()}
			got, err := o.fetchStorage(ctx, p)
			switch {
			case err == nil:
				if got.Hostname == "" {
					got.Hostname = rows[i].Hostname
				}
				rows[i] = *got
			case errors.Is(err, errNoStorage):
				rows[i].Reachable = true
			}
		}()
	}
	wg.Wait()
	out.Nodes = append(out.Nodes, rows...)
	return out
}

// ServeStorage answers the local socket: GET /storage/local and
// /storage/cluster.
func (o *Overview) ServeStorage(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	if o.Storage == nil || (scope != "local" && scope != "cluster") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o.ClusterStorage(r.Context(), scope == "local"))
}
