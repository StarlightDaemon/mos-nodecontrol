package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

// network is everything the rest of the agent needs from the part that talks
// to the LAN. A single-process agent uses netSide directly (localNetwork);
// with privilege separation the same netSide runs in the network process and
// the main process reaches it through splitNetwork (docs/PRIVSEP.md).
type network interface {
	// Begin is called once the local socket is open, before the node has an
	// identity.
	Begin(ctx context.Context)
	// Start begins pairing work, the listener and discovery, once the node
	// has its identity.
	Start(ctx context.Context)
	// Reload brings the listener and discovery in line with the registry and
	// the cluster address after either changed.
	Reload()
	Observe(ctx context.Context) ([]federation.Observation, error)
	// Ping checks every paired server once (alerts).
	Ping(ctx context.Context) ([]federation.Liveness, error)
	DiscoveryStatus() federation.DiscoveryStatus
	// Routes registers the local-socket routes that need the network side.
	Routes(m *http.ServeMux, ready func() error)
	// AutoLock turns the pairing lock on as this server's own act, when the
	// automatic lock's period is over (D-039). There is no counterpart that
	// unlocks.
	AutoLock(ctx context.Context) error
	// Describe is a short text for the local status, or "".
	Describe() (state string, warning string)
	// Wake sends one Wake-on-LAN packet on the cluster interface (D-071).
	Wake(ctx context.Context, mac string) error
	Stop()
}

// netOptions is what netSide needs to know, wherever it runs.
type netOptions struct {
	Dir                 string // where the registry and address are read
	PeerListen          string
	LAN                 bool
	Discovery           bool
	AcceptIntroductions bool
	LongCode            bool // ask for the 10-digit pairing code
	// Compatible and Identified say whether this server may be on the LAN.
	Compatible func() bool
	Identified func() bool
	Log        func(msg string, args ...any)
	Warn       func(msg string, args ...any)
	Notify     func(title, message string)
	// OpenDiscovery replaces the multicast socket (tests).
	OpenDiscovery func(federation.NetInterface, netip.Addr) (federation.PacketConn, error)
	// AddressCheck is how often a paired server checks that it still has
	// its cluster address; zero means once a minute.
	AddressCheck time.Duration
}

func (o netOptions) addressCheck() time.Duration {
	if o.AddressCheck > 0 {
		return o.AddressCheck
	}
	return time.Minute
}

// netSide owns the listener, discovery and pairing.
type netSide struct {
	opts      netOptions
	overview  *federation.Overview
	listener  *federation.Listener
	discovery *federation.Discovery
	pairing   *federation.Pairing
	base      context.Context // the listener's lifetime
	run       context.Context // background work's lifetime
	tell      chan struct{}   // a reload happened: the address may be new
	work      sync.WaitGroup
}

func newNetSide(base, run context.Context, overview *federation.Overview, opts netOptions) *netSide {
	n := &netSide{opts: opts, overview: overview, base: base, run: run, tell: make(chan struct{}, 1)}
	n.listener = federation.NewListener(overview)
	n.discovery = federation.NewDiscovery(overview)
	n.discovery.Log, n.discovery.Base = opts.Log, run
	if opts.OpenDiscovery != nil {
		n.discovery.Open = opts.OpenDiscovery
	}
	n.pairing = federation.NewPairing(overview)
	n.pairing.Log, n.pairing.AcceptIntroductions = opts.Log, opts.AcceptIntroductions
	n.pairing.LongCode = opts.LongCode
	n.pairing.Notify = opts.Notify
	n.pairing.Reload = n.Reload
	overview.Pair, overview.Discovery = n.pairing, n.discovery
	return n
}

// Reload is cheap when nothing changed.
func (n *netSide) Reload() {
	if !n.opts.LAN || !n.opts.Compatible() || !n.opts.Identified() {
		n.listener.Stop()
		n.discovery.Stop()
		return
	}
	if chosen, err := n.overview.Net.AutoSelect(n.opts.Dir, n.opts.PeerListen); err == nil && chosen != "" {
		n.opts.Log("cluster address chosen automatically", "address", chosen)
	}
	// A paired server keeps its address unless it has lost it (a new DHCP
	// lease): then it takes the one clear new answer and tells the others.
	if moved, err := n.overview.Net.Follow(n.opts.Dir); err == nil && moved != "" {
		n.opts.Log("this server's address changed; telling the paired servers")
	}
	address := n.overview.Address()
	n.listener.Reload(n.base, address, func(err error) { n.opts.Warn("peer listener unavailable", "err", err) })
	n.discovery.Reload(n.run, address, n.opts.Discovery)
	select {
	case n.tell <- struct{}{}:
	default:
	}
}

// watch keeps the paired servers informed of this server's address. Once a
// minute it checks that the cluster address is still assigned here (one
// interface listing); after a change, and after every start, it tells each
// paired server that has not acknowledged the address, trying again with
// growing pauses while some cannot be reached.
func (n *netSide) watch(ctx context.Context) {
	check := time.NewTicker(n.opts.addressCheck())
	defer check.Stop()
	retry, due := time.Duration(0), time.Time{} // when to tell again; zero: nobody is waiting
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.tell:
			retry = 0
		case <-check.C:
			if lost, _ := n.overview.Net.Lost(n.opts.Dir); lost {
				n.Reload() // follows the address and comes back here through n.tell
			}
			if due.IsZero() || time.Now().Before(due) {
				continue
			}
		}
		if !n.opts.LAN || !n.opts.Identified() {
			continue
		}
		if n.overview.TellEndpoint(ctx) == 0 {
			retry, due = 0, time.Time{}
		} else {
			retry = min(15*time.Minute, max(n.opts.addressCheck(), 2*retry))
			due = time.Now().Add(retry)
		}
	}
}

func (n *netSide) Start(ctx context.Context) {
	n.pairing.Start(ctx)
	n.work.Add(1)
	go func() { defer n.work.Done(); n.watch(ctx) }()
	n.Reload()
	// Without a cluster address the network may simply not be up yet.
	// Look again for the first ten minutes, then leave it to the page.
	for wait, waited := 5*time.Second, time.Duration(0); n.overview.Address() == "" && waited < 10*time.Minute; wait = min(time.Minute, 2*wait) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		waited += wait
		n.Reload()
	}
}

func (n *netSide) Begin(context.Context) {}

func (n *netSide) Stop() {
	n.discovery.Stop()
	n.pairing.Wait()
	n.work.Wait()
	n.listener.Stop()
}

func (n *netSide) Observe(ctx context.Context) ([]federation.Observation, error) {
	return n.overview.Observe(ctx)
}

func (n *netSide) Ping(ctx context.Context) ([]federation.Liveness, error) {
	return n.overview.PingPeers(ctx)
}

func (n *netSide) DiscoveryStatus() federation.DiscoveryStatus { return n.discovery.Status() }

func (n *netSide) Describe() (string, string) { return "", "" }

func (n *netSide) AutoLock(ctx context.Context) error { return n.pairing.LockByServer(ctx) }

// pair carries out one action. It is the console path (nodecontrold pair
// ...) and, with privilege separation, also how the main process passes on
// what an administrator chose on the page.
func (n *netSide) pair(ctx context.Context, req federation.PairAction) (any, error) {
	var out any = true
	var err error
	switch req.Action {
	case "request":
		ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
		defer cancel()
		out, err = n.pairing.Request(ctx, req.Pin, req.Endpoint, req.Address)
	case "all":
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		out, err = n.overview.PairAll(ctx)
	case "selected":
		out, err = n.overview.PairSelected(ctx, req.Targets)
	case "lock", "unlock":
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		err = n.pairing.SetLocked(ctx, req.Action == "lock")
	case "approve":
		err = n.pairing.Approve(req.ID)
	case "decline":
		err = n.pairing.Decline(req.ID)
	case "cancel":
		err = n.pairing.Cancel(ctx, req.ID)
	case "scan":
		err = n.discovery.StartScan()
	default:
		err = errors.New("unknown pairing action")
	}
	return out, err
}

func readPairRequest(w http.ResponseWriter, r *http.Request) (federation.PairAction, error) {
	var req federation.PairAction
	// Room for 32 reviewed discovery entries, still bounded before decoding.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	return req, err
}

// Routes registers the read-only views and the pairing actions. ready gates
// the actions (the local socket admits only the service account).
func (n *netSide) Routes(m *http.ServeMux, ready func() error) {
	m.Handle("GET /federation", n.overview)
	m.HandleFunc("GET /metrics/{scope}", n.overview.ServeMetrics)
	m.HandleFunc("GET /metrics/{scope}/{id}", n.overview.ServeMetrics)
	m.HandleFunc("GET /activity/{scope}", n.overview.ServeActivity)
	m.HandleFunc("GET /storage/{scope}", n.overview.ServeStorage)
	// The read-only server list omits all local comparisons. Only the
	// secure management page requests the full pairing state.
	m.HandleFunc("GET /discovery/servers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(n.overview.DiscoveredServers(version.Version))
	})
	state := func(w http.ResponseWriter, _ *http.Request) {
		if n.opts.Identified() {
			// The network may have come up, or the address changed, since
			// the agent started. An unpaired node follows it.
			if peers, err := federation.Peers(n.opts.Dir); n.overview.Address() == "" || (err == nil && len(peers) == 0) {
				n.Reload()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(n.overview.State(version.Version))
	}
	m.HandleFunc("GET /discovery", state)
	m.HandleFunc("POST /discovery/query", func(w http.ResponseWriter, r *http.Request) {
		_ = n.discovery.Query() // rate-limited; nothing to report when discovery is off
		state(w, r)
	})
	m.HandleFunc("GET /pairing", func(w http.ResponseWriter, _ *http.Request) {
		requests, outgoing, events := n.pairing.View()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"requests": requests, "outgoing": outgoing, "events": events})
	})
	m.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) {
		req, err := readPairRequest(w, r)
		if err == nil {
			err = ready()
		}
		var out any
		if err == nil {
			out, err = n.pair(r.Context(), req)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}

// auditedRegistry records every server added to the registry in the
// activity record. With privilege separation the helper does the same.
type auditedRegistry struct {
	federation.FileRegistry
	add func(kind, actor, subject, detail string)
}

func (r auditedRegistry) Add(peer federation.Peer, window int64) error {
	err := r.FileRegistry.Add(peer, window)
	if err == nil {
		r.add(audit.PeerAdded, audit.Server, peer.Fingerprint, "paired")
	}
	return err
}

func (r auditedRegistry) MoveEndpoint(pin, node, endpoint string) (bool, error) {
	changed, err := r.FileRegistry.MoveEndpoint(pin, node, endpoint)
	if changed {
		r.add(audit.AddressChanged, audit.Peer, pin, "")
	}
	return changed, err
}

func (r auditedRegistry) AddIntroduced(peer federation.Peer, window int64) (bool, error) {
	already, err := r.FileRegistry.AddIntroduced(peer, window)
	if err == nil && !already {
		r.add(audit.PeerAdded, audit.Server, peer.Fingerprint, "introduced")
	}
	return already, err
}

func (r auditedRegistry) FinishEnrollment(window int64, pin string) (bool, error) {
	closed, err := r.FileRegistry.FinishEnrollment(window, pin)
	if closed && r.add != nil {
		r.add(audit.PairingLocked, audit.Server, "", "completed")
	}
	return closed, err
}
