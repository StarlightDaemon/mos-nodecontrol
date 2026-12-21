package federation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/usage"
)

// NodeMetrics is what one server tells an enrolled peer about its system
// load: an allowlist, like Node. It carries no addresses, interface names,
// mount paths, process names or error text.
type NodeMetrics struct {
	NodeID        string  `json:"node_id"`
	Hostname      string  `json:"hostname,omitempty"`
	Status        string  `json:"status,omitempty"`
	PluginVersion string  `json:"plugin_version,omitempty"`
	MOSVersion    *string `json:"mos_version"`
	Epoch         string  `json:"epoch,omitempty"`
	HistorySince  int64   `json:"history_since,omitempty"`
	// History lists the resolutions this server offers beyond "fine" and
	// "coarse" ("5m", "1h"). A server on 0.9.14 or older sends none and is
	// never asked for them.
	History []string `json:"history,omitempty"`
	// SupportedMOS lists the MOS versions this server's MOS NodeControl runs
	// on. A server on 0.9.14 sends none, which the page shows as "not
	// reported", different from an empty list.
	SupportedMOS []string         `json:"supported_mos,omitempty"`
	Static       *metrics.Static  `json:"static,omitempty"`
	Current      *metrics.Current `json:"current,omitempty"`
	Series       *metrics.Series  `json:"series,omitempty"`
	// Usage is each workload's CPU and memory, at most usage.Max (D-068).
	// A server on an older version sends none.
	Usage []usage.Workload `json:"workload_usage,omitempty"`
}

// ClusterNode is one row of the cluster view the page asks for.
type ClusterNode struct {
	NodeMetrics
	Local     bool  `json:"local"`
	Reachable bool  `json:"reachable"`
	LastSeen  int64 `json:"last_seen,omitempty"`
	// Legacy marks a peer too old to answer /v1/metrics; Resources and Pool
	// then hold what its /v1/node answer offers.
	Legacy     bool           `json:"legacy,omitempty"`
	Restricted bool           `json:"restricted,omitempty"`
	Resources  *mos.Resources `json:"resources,omitempty"`
	Pool       *metrics.Pool  `json:"pool,omitempty"`
}

// ClusterMetrics is this server plus every paired server. Cursor goes back
// in the next request so only newer history points are returned.
type ClusterMetrics struct {
	ObservedAt int64         `json:"observed_at"`
	Ready      bool          `json:"ready"` // this server has its identity
	Res        string        `json:"res"`
	Cursor     string        `json:"cursor"`
	Nodes      []ClusterNode `json:"nodes"`
}

const (
	// A peer that failed is not asked again for this long; its last data is
	// shown as stale meanwhile, so one dead server does not slow every poll.
	metricsRetry = 15 * time.Second
	// Several pages and widgets polling at once share one answer this fresh.
	metricsFresh = 2 * time.Second
	// A peer too old for /v1/metrics is asked again this often.
	legacyRecheck = time.Minute
	staticMaxAge  = 10 * time.Minute
)

type peerMetrics struct {
	busy       bool
	node       NodeMetrics // without Series
	series     map[string]*metrics.Series
	fetched    map[string]time.Time
	staticAt   time.Time
	lastSeen   time.Time
	reachable  bool
	retryAt    time.Time
	legacy     bool
	restricted bool
	legacyAt   time.Time
	resources  *mos.Resources
	pool       *metrics.Pool
}

type metricsCache struct {
	mu    sync.Mutex
	peers map[string]*peerMetrics // by key fingerprint
	// Zero means the defaults above; tests shorten them.
	retry, fresh, legacy time.Duration
}

// InternalInterface reports container, virtual-machine and overlay
// interfaces, which never count as physical network ports.
func InternalInterface(name string) bool { return internalInterface(name) }

// PrimaryInterface names the interface that holds the cluster address, or
// else the one with the default route. The name stays inside the agent.
func (o *Overview) PrimaryInterface() string {
	address := o.Address()
	if address == "" {
		address, _ = o.Net.DefaultEndpoint()
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return ""
	}
	iface, _, err := o.Net.Subnet(ap.Addr())
	if err != nil {
		return ""
	}
	return iface.Name
}

// localMetrics builds this server's answer. since and epoch select a delta;
// a different epoch (the asker last saw an earlier run) returns everything.
func (o *Overview) localMetrics(res string, since uint64, epoch string, static, series bool) NodeMetrics {
	if o.MetricsFrom != nil {
		return o.MetricsFrom(res, since, epoch, static, series)
	}
	r := o.report()
	n := NodeMetrics{Hostname: r.Hostname, Status: r.Status, PluginVersion: r.PluginVersion, MOSVersion: r.MOSVersion}
	if r.NodeID != nil {
		n.NodeID = *r.NodeID
	}
	n.SupportedMOS = mos.SupportedList()
	if o.Metrics == nil {
		return n
	}
	n.Epoch, n.HistorySince, n.Current = o.Metrics.Epoch(), o.Metrics.Since(), o.Metrics.Current()
	if o.Usage != nil {
		n.Usage = o.Usage()
	}
	n.History = metrics.LongHistory
	if static {
		st := o.Metrics.Static()
		n.Static = &st
	}
	if series {
		if epoch != n.Epoch {
			since = 0
		}
		n.Series = o.Metrics.Series(res).Since(since)
	}
	return n
}

func resolution(value string) (string, bool) {
	if value == "" {
		return metrics.Fine, true
	}
	return value, metrics.Limit(value) != 0
}

// handleMetrics answers GET /v1/metrics for an enrolled peer.
func (o *Overview) handleMetrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, ok := resolution(q.Get("res"))
	since, err := strconv.ParseUint(q.Get("since"), 10, 64)
	if q.Get("since") == "" {
		since, err = 0, nil
	}
	if !ok || err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	n := o.localMetrics(res, since, q.Get("epoch"), q.Get("static") != "0", true)
	if n.NodeID == "" {
		http.Error(w, "identity unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(n)
}

var errNoMetrics = errors.New("peer has no metrics route")
var errLimitedMetrics = errors.New("peer restricted inventory")

func (o *Overview) fetchMetrics(ctx context.Context, p Peer, res string, since uint64, epoch string, static bool) (*NodeMetrics, error) {
	c, err := o.tls(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	q := url.Values{"res": {res}, "since": {strconv.FormatUint(since, 10)}, "epoch": {epoch}, "static": {"0"}}
	if static {
		q.Set("static", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+p.Endpoint+"/v1/metrics?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoMetrics
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, errLimitedMetrics
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("peer metrics unavailable")
	}
	var n NodeMetrics
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(&n); err != nil {
		return nil, err
	}
	if n.NodeID != p.NodeID {
		return nil, errors.New("metrics identity mismatch")
	}
	// Everything a peer sends is bounded and scrubbed before it is kept.
	if !cleanHostname(n.Hostname) {
		n.Hostname = ""
	}
	n.Status, n.PluginVersion, n.Epoch = short(n.Status, 16), short(n.PluginVersion, 32), short(n.Epoch, 32)
	if n.MOSVersion != nil {
		v := short(*n.MOSVersion, 32)
		n.MOSVersion = &v
	}
	var history []string
	for _, known := range metrics.LongHistory {
		if offers(n.History, known) {
			history = append(history, known)
		}
	}
	n.History = history
	n.SupportedMOS = cleanSupported(n.SupportedMOS)
	if n.Static != nil {
		n.Static.Clean()
	}
	if n.Current != nil {
		n.Current.Clean()
	}
	if n.Usage != nil {
		n.Usage = usage.Clean(n.Usage)
	}
	if n.Series != nil && (n.Series.Res != res || !n.Series.Valid()) {
		return nil, errors.New("malformed metrics history")
	}
	return &n, nil
}

var supportedMOSPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)

// cleanSupported keeps at most 16 well-formed version names from a peer. No
// valid entry at all gives nil, so the list stays "not reported".
func cleanSupported(in []string) []string {
	var out []string
	for _, v := range in {
		if len(out) == 16 {
			break
		}
		if len(v) <= 32 && supportedMOSPattern.MatchString(v) {
			out = append(out, v)
		}
	}
	return out
}

// short keeps printable ASCII without markup or path characters.
func short(s string, limit int) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s) && len(out) < limit; i++ {
		if c := s[i]; c > ' ' && c < 0x7f && c != '<' && c != '>' && c != '/' && c != '\\' && c != '"' && c != '&' {
			out = append(out, c)
		}
	}
	return string(out)
}

func (o *Overview) peerState(pin string) *peerMetrics {
	if o.mc.peers == nil {
		o.mc.peers = map[string]*peerMetrics{}
	}
	st := o.mc.peers[pin]
	if st == nil {
		st = &peerMetrics{series: map[string]*metrics.Series{}, fetched: map[string]time.Time{}}
		o.mc.peers[pin] = st
	}
	return st
}

// refreshPeer asks one peer for what is new and merges it into the cache.
// It does nothing when another request is already asking that peer, when the
// cache is fresh, or shortly after a failure.
func (o *Overview) refreshPeer(ctx context.Context, p Peer, res string) {
	retry, fresh := o.mc.retry, o.mc.fresh
	if retry == 0 {
		retry = metricsRetry
	}
	if fresh == 0 {
		fresh = metricsFresh
	}
	recheck := o.mc.legacy
	if recheck == 0 {
		recheck = legacyRecheck
	}
	now := time.Now()
	o.mc.mu.Lock()
	st := o.peerState(p.Fingerprint)
	if st.busy || now.Before(st.retryAt) || (st.reachable && now.Sub(st.fetched[res]) < fresh) {
		o.mc.mu.Unlock()
		return
	}
	st.busy = true
	// A longer range is asked for only from a server that said it has it; an
	// older server would refuse the request. It is asked for the one-minute
	// history instead, which keeps its card current, and has no line on the
	// longer chart.
	want := res
	if (res == metrics.Long || res == metrics.Hour) && !offers(st.node.History, res) {
		res = metrics.Coarse
	}
	var since uint64
	if s := st.series[res]; s != nil {
		since = s.Last()
	}
	epoch := st.node.Epoch
	static := st.node.Static == nil || now.Sub(st.staticAt) > staticMaxAge
	legacy := st.legacy && now.Sub(st.legacyAt) < recheck
	o.mc.mu.Unlock()

	var n *NodeMetrics
	var old *Node
	var err error
	if !legacy {
		n, err = o.fetchMetrics(ctx, p, res, since, epoch, static)
	}
	limited := errors.Is(err, errLimitedMetrics)
	if legacy || errors.Is(err, errNoMetrics) || limited {
		// An older MOS NodeControl: fall back to what /v1/node offers.
		old, err = o.fetch(ctx, p)
	}

	now = time.Now()
	o.mc.mu.Lock()
	defer o.mc.mu.Unlock()
	st.busy = false
	if limited || (old != nil && old.Workloads.Status == "restricted") {
		// A deliberate denial is neither a stale metrics poll nor an
		// obsolete agent. Drop every cached sample, even if the health
		// request also failed. Retry /metrics after the normal freshness
		// interval so a grant can take effect without a restart.
		*st = peerMetrics{restricted: true, lastSeen: st.lastSeen,
			series: map[string]*metrics.Series{}, fetched: map[string]time.Time{res: now, want: now}}
		if err != nil || old == nil {
			st.retryAt = now.Add(retry)
			return
		}
		st.reachable, st.lastSeen = true, now
		st.node = NodeMetrics{NodeID: p.NodeID, Status: short(old.Status, 16), PluginVersion: short(old.PluginVersion, 32), MOSVersion: old.MOSVersion}
		if cleanHostname(old.Hostname) {
			st.node.Hostname = old.Hostname
		}
		return
	}
	if err != nil {
		st.reachable, st.retryAt = false, now.Add(retry)
		return
	}
	st.restricted = false
	st.reachable, st.lastSeen, st.retryAt = true, now, time.Time{}
	st.fetched[res] = now
	if want != res && (old != nil || !offers(n.History, want)) {
		st.fetched[want] = now // nothing more to ask this server for
	}
	if old != nil {
		if !legacy {
			st.legacyAt = now // /v1/metrics was just tried
		}
		st.legacy, st.series = true, map[string]*metrics.Series{}
		st.node = NodeMetrics{NodeID: old.NodeID, Status: short(old.Status, 16), PluginVersion: short(old.PluginVersion, 32), MOSVersion: old.MOSVersion}
		if cleanHostname(old.Hostname) {
			st.node.Hostname = old.Hostname
		}
		resources := old.Resources
		st.resources, st.pool = &resources, nil
		if old.PoolName != nil && old.PoolSpace != nil {
			st.pool = &metrics.Pool{Name: short(*old.PoolName, 64), Total: old.PoolSpace.Total, Available: old.PoolSpace.Available}
		}
		return
	}
	if st.legacy || n.Epoch != st.node.Epoch {
		// The peer was updated or restarted: its sequence numbers began again.
		st.series, st.fetched = map[string]*metrics.Series{}, map[string]time.Time{res: now}
	}
	st.legacy, st.resources, st.pool = false, nil, nil
	series, static2 := n.Series, n.Static
	n.Series = nil
	if static2 == nil {
		n.Static = st.node.Static
	} else {
		st.staticAt = now
	}
	st.node = *n
	if series != nil {
		limit := metrics.Limit(res)
		if st.series[res] == nil {
			st.series[res] = &metrics.Series{}
		}
		st.series[res].Append(series, limit)
	}
}

type cursorEntry struct {
	Epoch string `json:"e"`
	Seq   uint64 `json:"s"`
}

func decodeCursor(text string) map[string]cursorEntry {
	out := map[string]cursorEntry{}
	if raw, err := base64.RawURLEncoding.DecodeString(text); err == nil && len(text) <= 16<<10 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func encodeCursor(c map[string]cursorEntry) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func copySeries(s *metrics.Series) *metrics.Series {
	out := &metrics.Series{}
	full := s.Full
	out.Append(s, metrics.HourLen) // the longest ring: a copy drops nothing
	out.Full = full
	return out
}

// Cluster returns the metrics of this server and its paired servers. Peers
// are asked only now, when a page or widget wants the answer: an idle cluster
// exchanges nothing. only limits the answer to one node ID; current leaves
// the history out.
func (o *Overview) Cluster(parent context.Context, res, cursor, only string, current bool) ClusterMetrics {
	seen := decodeCursor(cursor)
	next := map[string]cursorEntry{}
	out := ClusterMetrics{ObservedAt: time.Now().Unix(), Res: res, Nodes: []ClusterNode{}}

	local := o.localMetrics(res, 0, "", true, false)
	out.Ready = local.NodeID != ""
	key := local.NodeID
	if key == "" {
		key = "-"
	}
	if only == "" || only == local.NodeID {
		if o.hasMetrics() && !current {
			since := uint64(0)
			if c, ok := seen[key]; ok && c.Epoch == local.Epoch {
				since = c.Seq
			}
			if o.MetricsFrom != nil {
				local.Series = o.MetricsFrom(res, since, local.Epoch, false, true).Series
				if local.Series == nil {
					local.Series = &metrics.Series{}
				}
			} else {
				local.Series = o.Metrics.Series(res).Since(since)
			}
			next[key] = cursorEntry{local.Epoch, max(local.Series.Last(), since)}
			if local.Series.Len() > 0 {
				next[key] = cursorEntry{local.Epoch, local.Series.Last()}
			}
		}
		out.Nodes = append(out.Nodes, ClusterNode{NodeMetrics: local, Local: true, Reachable: true, LastSeen: out.ObservedAt})
	}

	var peers []Peer
	if out.Ready {
		all, _ := Peers(o.dir)
		for _, p := range all {
			if only == "" || only == p.NodeID {
				peers = append(peers, p)
			}
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.refreshPeer(ctx, p, res)
			if res == metrics.Long || res == metrics.Hour {
				// The first answer says whether this server has the longer
				// history; if it does, ask for it now. Otherwise this does
				// nothing.
				o.refreshPeer(ctx, p, res)
			}
		}()
	}
	wg.Wait()

	o.mc.mu.Lock()
	defer o.mc.mu.Unlock()
	for _, p := range peers {
		st := o.peerState(p.Fingerprint)
		row := ClusterNode{NodeMetrics: st.node, Reachable: st.reachable, Legacy: st.legacy, Restricted: st.restricted, Resources: st.resources, Pool: st.pool}
		row.NodeID = p.NodeID
		if !st.lastSeen.IsZero() {
			row.LastSeen = st.lastSeen.Unix()
		}
		if s := st.series[res]; s != nil && !current && !st.legacy {
			since := uint64(0)
			if c, ok := seen[p.NodeID]; ok && c.Epoch == st.node.Epoch {
				since = c.Seq
			}
			row.Series = copySeries(s.Since(since))
			next[p.NodeID] = cursorEntry{st.node.Epoch, s.Last()}
		}
		out.Nodes = append(out.Nodes, row)
	}
	// Forget peers that are no longer enrolled.
	if only == "" {
		keep := map[string]bool{}
		for _, p := range peers {
			keep[p.Fingerprint] = true
		}
		for pin := range o.mc.peers {
			if !keep[pin] {
				delete(o.mc.peers, pin)
			}
		}
	}
	out.Cursor = encodeCursor(next)
	return out
}

// ServeMetrics answers the local socket: GET /metrics/local,
// /metrics/cluster and /metrics/node/{id}, with res, since (a cursor) and
// current=1 as query parameters. Read-only.
func (o *Overview) ServeMetrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, ok := resolution(q.Get("res"))
	if !ok {
		http.Error(w, "res must be fine, coarse, 5m or 1h", http.StatusBadRequest)
		return
	}
	var out any
	switch scope := r.PathValue("scope"); scope {
	case "local":
		out = o.localMetrics(res, 0, "", true, true)
	case "cluster":
		out = o.Cluster(r.Context(), res, q.Get("since"), "", q.Get("current") == "1")
	case "node":
		id := r.PathValue("id")
		if id == "" {
			http.Error(w, "node ID required", http.StatusBadRequest)
			return
		}
		out = o.Cluster(r.Context(), res, q.Get("since"), id, q.Get("current") == "1")
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (o *Overview) hasMetrics() bool { return o.Metrics != nil || o.MetricsFrom != nil }

func offers(history []string, res string) bool {
	for _, h := range history {
		if h == res {
			return true
		}
	}
	return false
}
