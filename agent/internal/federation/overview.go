package federation

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/usage"
)

// Node exposes an allowlist of public inventory fields to a mutually enrolled
// peer. Local paths, detailed errors, log settings and credentials stay local.
type Node struct {
	Hostname      string             `json:"hostname,omitempty"`
	Workloads     inventory.Snapshot `json:"workloads"`
	NodeID        string             `json:"node_id"`
	Status        string             `json:"status"`
	PluginVersion string             `json:"plugin_version"`
	MOSVersion    *string            `json:"mos_version"`
	ObservedAt    string             `json:"observed_at"`
	Resources     mos.Resources      `json:"resources"`
	PoolName      *string            `json:"pool_name,omitempty"`
	PoolSpace     *mos.PoolSpace     `json:"pool_space,omitempty"`
}
type Observation struct {
	Peer      Peer       `json:"peer"`
	Node      *Node      `json:"node,omitempty"`
	Reachable bool       `json:"reachable"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
}
type Overview struct {
	Control   func(string, http.ResponseWriter, *http.Request)
	Inventory *inventory.Adapter
	// Pair and Discovery are optional: without them the listener serves
	// enrolled peers only.
	Pair      *Pairing
	Discovery *Discovery
	// Metrics is this server's sampler. Without it the listener has no
	// /v1/metrics route, exactly like a version from before the dashboard.
	Metrics MetricsSource
	mc      metricsCache
	// The four seams below are nil in a single-process agent. The network
	// process sets them, because it has no state directory, key, sampler or
	// inventory of its own (docs/PRIVSEP.md, seams.go).
	Keys     Keys
	Registry Registry
	// Local replaces the /v1/node answer; MetricsFrom the /v1/metrics one.
	Local func(context.Context) (Node, bool)
	// View checks the authenticated link against the main process's
	// current decision, even if its network mirror is out of date.
	View        func(context.Context, Peer) (bool, error)
	MetricsFrom func(res string, since uint64, epoch string, static, series bool) NodeMetrics
	// Activity returns this server's activity record after a cursor; nil
	// means the listener has no /v1/activity route, like an older version.
	// Audit adds one entry to it (kind, actor, subject, detail: package audit).
	Activity func(epoch string, since uint64) audit.Answer
	Audit    func(kind, actor, subject, detail string)
	// Storage returns this server's storage report (package storage); nil
	// means the listener has no /v1/storage route, like an older version.
	Storage func() storage.Answer
	// Usage returns each workload's CPU and memory (D-068); nil leaves it
	// out of the metrics answer.
	Usage func() []usage.Workload
	// Alerting reports whether this server sends notices about other
	// servers (package alerts); nil means it does not.
	Alerting func() bool
	// Saved acknowledges an authoritative, durable write of pairing.json.
	// In split mode only the main process writes it and refreshes the copy.
	Saved func(name string, content []byte) error
	// Net reads the host's interfaces; Address returns the cluster address.
	Net     Network
	Address func() string
	// Listen opens the peer listener; nil means TCP. Tests use a Unix socket.
	Listen func(address string) (net.Listener, error)
	dial   func(context.Context, string, string) (net.Conn, error) // nil uses the configured LAN endpoints
	dir    string
	report func() health.Report
	mu     sync.Mutex
	cache  map[string]Observation
	ep     endpointState
	pings  pingState
}

func NewOverview(dir string, report func() health.Report) *Overview {
	o := &Overview{Inventory: inventory.New(""), Net: System, dir: dir, report: report, cache: map[string]Observation{}}
	o.Address = func() string { return ListenAddress(dir, "") }
	return o
}

// UseDialer replaces how this node connects to peers. Tests in other
// packages use it to route peer traffic over Unix sockets.
func (o *Overview) UseDialer(dial func(context.Context, string, string) (net.Conn, error)) {
	o.dial = dial
}

func (o *Overview) local(ctx context.Context) (Node, bool) {
	if o.Local != nil {
		return o.Local(ctx)
	}
	r := o.report()
	if r.NodeID == nil {
		return Node{}, false
	}
	return Node{r.Hostname, o.Inventory.Read(ctx), *r.NodeID, r.Status, r.PluginVersion, r.MOSVersion, r.ObservedAt, r.Resources, r.Pool.Name, r.Pool.Space}, true
}

type callerKey struct{}

func (o *Overview) view(ctx context.Context, p Peer) (bool, error) {
	if o.View != nil {
		return o.View(ctx, p)
	}
	a, err := AccessFor(o.dir, p.NodeID)
	if err != nil || a.Fingerprint != p.Fingerprint {
		return false, ErrNotEnrolled
	}
	return a.Allow.Inventory, nil
}

func (o *Overview) details(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, err := o.view(r.Context(), r.Context().Value(callerKey{}).(Peer)); err != nil || !ok {
			http.Error(w, "inventory permission required on this server", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// PeerHandler serves the LAN listener. Only /v1/pair/ accepts a caller that
// is not enrolled; every other path answers 403 unless the client certificate
// belongs to an enrolled peer with the registered node ID.
func (o *Overview) PeerHandler() http.Handler {
	enrolled := http.NewServeMux()
	enrolled.HandleFunc("GET /v1/node", func(w http.ResponseWriter, r *http.Request) {
		full, err := o.view(r.Context(), r.Context().Value(callerKey{}).(Peer))
		if err != nil {
			http.Error(w, "peer authorization failed", http.StatusForbidden)
			return
		}
		var n Node
		var ready bool
		if full {
			n, ready = o.local(r.Context())
		} else {
			// Construct a summary from public identity fields. Do not
			// request workload data to produce the restricted view.
			f := o.report()
			if f.NodeID != nil {
				n = Node{NodeID: *f.NodeID, Hostname: f.Hostname, Status: f.Status, PluginVersion: f.PluginVersion, MOSVersion: f.MOSVersion,
					ObservedAt: time.Now().UTC().Format(time.RFC3339), Workloads: inventory.Snapshot{Status: "restricted", Items: []inventory.Workload{}}}
				ready = true
			}
		}
		if !ready {
			http.Error(w, "identity unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(n)
	})
	if o.hasMetrics() {
		enrolled.HandleFunc("GET /v1/metrics", o.details(o.handleMetrics))
	}
	if o.Activity != nil {
		enrolled.HandleFunc("GET /v1/activity", o.details(o.handleActivity))
	}
	if o.Storage != nil {
		enrolled.HandleFunc("GET /v1/storage", o.details(o.handleStorage))
	}
	if o.Control != nil {
		enrolled.HandleFunc("/v1/control/", func(w http.ResponseWriter, r *http.Request) {
			o.Control(r.Context().Value(callerKey{}).(Peer).NodeID, w, r)
		})
	}
	if o.Pair != nil {
		enrolled.HandleFunc("POST /v1/peers/introduce", o.Pair.handleIntroduce)
	}
	enrolled.HandleFunc("POST /v1/peers/endpoint", o.handleEndpoint)
	enrolled.HandleFunc("GET /v1/ping", o.handlePing)
	root := http.NewServeMux()
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "mutual TLS required", http.StatusForbidden)
			return
		}
		p, err := authenticate(o.dir, "", r.TLS.PeerCertificates, time.Now())
		if err != nil {
			http.Error(w, "peer authorization failed", http.StatusForbidden)
			return
		}
		if o.Pair != nil {
			o.Pair.seen(p)
		}
		enrolled.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, p)))
	})
	if o.Pair != nil {
		o.Pair.routes(root)
	}
	return root
}

func (o *Overview) fetch(ctx context.Context, p Peer) (*Node, error) {
	c, err := o.tls(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+p.Endpoint+"/v1/node", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("peer inventory unavailable")
	}
	var n Node
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(&n); err != nil {
		return nil, err
	}
	if n.NodeID != p.NodeID {
		return nil, errors.New("inventory identity mismatch")
	}
	return &n, nil
}

func (o *Overview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rows, err := o.Observe(r.Context())
	if err != nil {
		http.Error(w, "peer registry unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rows)
}

func (o *Overview) Observe(parent context.Context) ([]Observation, error) {
	peers, err := Peers(o.dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	results := make(chan Observation, len(peers))
	for _, p := range peers {
		go func() {
			n, err := o.fetch(ctx, p)
			result := Observation{Peer: p, Node: n, Reachable: err == nil}
			if err == nil {
				now := time.Now().UTC()
				result.LastSeen = &now
			}
			results <- result
		}()
	}
	rows := make([]Observation, 0, len(peers))
	for range peers {
		row := <-results
		o.mu.Lock()
		if row.Reachable {
			o.cache[row.Peer.Fingerprint] = row
		} else if old, ok := o.cache[row.Peer.Fingerprint]; ok {
			row.Node = old.Node
			row.LastSeen = old.LastSeen
		}
		o.mu.Unlock()
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Peer.NodeID < rows[j].Peer.NodeID })
	return rows, nil
}

// ServePeers runs the LAN listener on the chosen cluster address. It runs
// with no peers too, because the pairing routes are how the first peer arrives.
func (o *Overview) ServePeers(ctx context.Context, address string) error {
	if err := LANEndpoint(address); err != nil {
		return err
	}
	c, err := o.tls("")
	if err != nil {
		return err
	}
	listen := o.Listen
	if listen == nil {
		listen = func(address string) (net.Listener, error) { return net.Listen("tcp", address) }
	}
	ln, err := listen(address)
	if err != nil {
		return err
	}
	return serve(ctx, ln, c, o.PeerHandler())
}

// maxConnections bounds the LAN listener. Any host on the LAN can open a
// connection before it is authenticated; this keeps a flood from using up
// the agent's file descriptors. Short timeouts free the slots again.
const maxConnections = 128

type limitedListener struct {
	net.Listener
	slots chan struct{}
}
type limitedConn struct {
	net.Conn
	once  sync.Once
	slots chan struct{}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	l.slots <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, slots: l.slots}, nil
}
func (c *limitedConn) Close() error {
	c.once.Do(func() { <-c.slots })
	return c.Conn.Close()
}

func serve(ctx context.Context, ln net.Listener, c *tls.Config, handler http.Handler) error {
	ln = &limitedListener{ln, make(chan struct{}, maxConnections)}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 4 * time.Hour, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192,
		// Any host on the LAN can start a handshake; failed ones are not worth a log line each.
		ErrorLog: log.New(io.Discard, "", 0)}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err := srv.Serve(tls.NewListener(ln, c))
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (o *Overview) Client(id string) (*http.Client, string, error) {
	peers, err := Peers(o.dir)
	if err != nil {
		return nil, "", err
	}
	for _, p := range peers {
		if p.NodeID == id {
			c, err := o.tls(p.Fingerprint)
			if err != nil {
				return nil, "", err
			}
			return &http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, "https://" + p.Endpoint + "/v1/control/", nil
		}
	}
	return nil, "", errors.New("node is not enrolled")
}
