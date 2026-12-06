package federation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

// The activity timeline (docs/FUTURE-FEATURES.md F-04, DECISIONS D-027).
// Each server keeps its own record (package audit). Paired servers read each
// other's over GET /v1/activity, only while a page or the console asks, and
// the answers are shown side by side: every entry is labelled with the
// server that reported it, because a server can only speak for itself.

// NodeActivity is one server's part of the timeline.
type NodeActivity struct {
	NodeID   string `json:"node_id"`
	Hostname string `json:"hostname,omitempty"`
	Local    bool   `json:"local,omitempty"`
	// Reachable is false when the server did not answer: its entries are
	// missing from the timeline, which is not the same as nothing happening.
	Reachable bool `json:"reachable"`
	// Supported is false for a paired server whose version has no record.
	Supported bool `json:"supported"`
	audit.Answer
}

// ClusterActivity is the answer to the local socket.
type ClusterActivity struct {
	ObservedAt int64          `json:"observed_at"`
	Nodes      []NodeActivity `json:"nodes"`
	Cursor     string         `json:"cursor"`
}

var errNoActivity = errors.New("the paired server has no activity record")

// audit records one entry when the composition gave a record to write to.
func (o *Overview) audit(kind, actor, subject, detail string) {
	if o.Audit != nil {
		o.Audit(kind, actor, subject, detail)
	}
}

// handleActivity answers GET /v1/activity for an enrolled peer.
func (o *Overview) handleActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, err := strconv.ParseUint(q.Get("since"), 10, 64)
	if q.Get("since") == "" {
		since, err = 0, nil
	}
	if err != nil || len(q.Get("epoch")) > 64 {
		http.Error(w, "since must be a number", http.StatusBadRequest)
		return
	}
	node, ready := o.local(r.Context())
	if !ready {
		http.Error(w, "identity unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(NodeActivity{NodeID: node.NodeID, Hostname: node.Hostname, Reachable: true, Supported: true, Answer: o.Activity(q.Get("epoch"), since)})
}

func (o *Overview) fetchActivity(ctx context.Context, p Peer, epoch string, since uint64) (*NodeActivity, error) {
	c, err := o.tls(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	q := url.Values{"since": {strconv.FormatUint(since, 10)}, "epoch": {epoch}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+p.Endpoint+"/v1/activity?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoActivity // a version from before the timeline
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("peer activity unavailable")
	}
	var n NodeActivity
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&n); err != nil {
		return nil, err
	}
	if n.NodeID != p.NodeID {
		return nil, errors.New("activity identity mismatch")
	}
	// Everything a peer sends is bounded and checked against the vocabulary
	// before it is shown.
	if !cleanHostname(n.Hostname) {
		n.Hostname = ""
	}
	n.Epoch = short(n.Epoch, 64)
	if len(n.Entries) > audit.MaxAnswer {
		n.Entries = n.Entries[len(n.Entries)-audit.MaxAnswer:]
	}
	kept := make([]audit.Entry, 0, len(n.Entries))
	for _, e := range n.Entries {
		if _, err := time.Parse(time.RFC3339, e.Time); err != nil {
			continue
		}
		if clean, ok := audit.Clean(e); ok {
			kept = append(kept, clean)
		}
	}
	n.Entries = kept
	n.Local, n.Reachable, n.Supported = false, true, true
	return &n, nil
}

// ClusterActivity asks this server and every paired server for entries after
// the cursor. Unlike metrics nothing is cached: the timeline is opened
// rarely, and a stale answer would hide the newest entries.
func (o *Overview) ClusterActivity(parent context.Context, cursor string, localOnly bool) ClusterActivity {
	seen := decodeCursor(cursor)
	next := map[string]cursorEntry{}
	out := ClusterActivity{ObservedAt: time.Now().Unix(), Nodes: []NodeActivity{}}
	node, ready := o.local(parent)
	key := node.NodeID
	if key == "" {
		key = "-"
	}
	local := NodeActivity{NodeID: node.NodeID, Hostname: node.Hostname, Local: true, Reachable: true, Supported: true, Answer: o.Activity(seen[key].Epoch, seen[key].Seq)}
	next[key] = cursorEntry{local.Epoch, local.Next}
	out.Nodes = append(out.Nodes, local)
	if !ready || localOnly {
		out.Cursor = encodeCursor(next)
		return out
	}
	all, _ := Peers(o.dir)
	peers := make([]Peer, 0, len(all))
	for _, p := range all {
		peers = append(peers, p)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	rows := make([]NodeActivity, len(peers))
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i] = NodeActivity{NodeID: p.NodeID, Hostname: o.hostname(p), Answer: audit.Answer{Entries: []audit.Entry{}}}
			got, err := o.fetchActivity(ctx, p, seen[p.NodeID].Epoch, seen[p.NodeID].Seq)
			switch {
			case err == nil:
				if got.Hostname == "" {
					got.Hostname = rows[i].Hostname
				}
				rows[i] = *got
			case errors.Is(err, errNoActivity):
				rows[i].Reachable = true // it answered; it just has no record
			}
		}()
	}
	wg.Wait()
	for _, row := range rows {
		if row.Reachable && row.Supported {
			next[row.NodeID] = cursorEntry{row.Epoch, row.Next}
		} else if old, ok := seen[row.NodeID]; ok {
			next[row.NodeID] = old // keep the place for when it answers again
		}
		out.Nodes = append(out.Nodes, row)
	}
	out.Cursor = encodeCursor(next)
	return out
}

// ServeActivity answers the local socket: GET /activity/local and
// /activity/cluster, with since (the cursor of the previous answer).
func (o *Overview) ServeActivity(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	if o.Activity == nil || (scope != "local" && scope != "cluster") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o.ClusterActivity(r.Context(), r.URL.Query().Get("since"), scope == "local"))
}
