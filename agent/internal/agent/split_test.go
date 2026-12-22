package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// These tests run the agent as it runs in production, in two halves that
// talk only over the two channels, but with the network half as a goroutine
// on an in-memory LAN. The real second process is tested in cmd/nodecontrold.

// memLAN is an in-memory network segment. Nothing here opens a socket.
type memLAN struct {
	mu        sync.Mutex
	listeners map[string]*memListener
	members   map[netip.Addr]*memPacket
	blocked   map[string]bool
	silent    map[string]bool
}

// silence makes an endpoint never answer, as a server that is powered off:
// a connection attempt waits until the caller gives up.
func (l *memLAN) silence(endpoint string, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.silent == nil {
		l.silent = map[string]bool{}
	}
	l.silent[endpoint] = on
}

// block makes an endpoint unreachable (or reachable again), as a server
// that is switched off would be.
func (l *memLAN) block(endpoint string, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked == nil {
		l.blocked = map[string]bool{}
	}
	l.blocked[endpoint] = on
}

func newMemLAN() *memLAN {
	return &memLAN{listeners: map[string]*memListener{}, members: map[netip.Addr]*memPacket{}}
}

type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	addr   net.Addr
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *memListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *memListener) Addr() net.Addr { return l.addr }

type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

func (l *memLAN) listen(endpoint string) (net.Listener, error) {
	ap, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return nil, err
	}
	ln := &memListener{conns: make(chan net.Conn), closed: make(chan struct{}), addr: net.TCPAddrFromAddrPort(ap)}
	l.mu.Lock()
	l.listeners[endpoint] = ln
	l.mu.Unlock()
	return ln, nil
}

func (l *memLAN) dial(from netip.Addr) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		l.mu.Lock()
		ln := l.listeners[addr]
		if l.blocked[addr] {
			ln = nil
		}
		silent := l.silent[addr]
		l.mu.Unlock()
		if silent {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if ln == nil {
			return nil, errors.New("connection refused")
		}
		client, server := net.Pipe()
		source := net.TCPAddrFromAddrPort(netip.AddrPortFrom(from, 40000))
		select {
		case ln.conns <- addrConn{server, ln.addr, source}:
			return addrConn{client, source, ln.addr}, nil
		case <-ln.closed:
		case <-ctx.Done():
		}
		client.Close()
		server.Close()
		return nil, errors.New("connection refused")
	}
}

type memPacket struct {
	lan    *memLAN
	ip     netip.Addr
	queue  chan memDatagram
	closed chan struct{}
	once   sync.Once
}
type memDatagram struct {
	data []byte
	src  netip.Addr
}

func (l *memLAN) packetConn(ip netip.Addr) *memPacket {
	c := &memPacket{lan: l, ip: ip, queue: make(chan memDatagram, 256), closed: make(chan struct{})}
	l.mu.Lock()
	l.members[ip] = c
	l.mu.Unlock()
	return c
}
func (c *memPacket) Receive(buf []byte) (int, netip.Addr, error) {
	select {
	case p := <-c.queue:
		return copy(buf, p.data), p.src, nil
	case <-c.closed:
		return 0, netip.Addr{}, net.ErrClosed
	}
}
func (c *memPacket) Send(data []byte) error {
	c.lan.mu.Lock()
	defer c.lan.mu.Unlock()
	for ip, other := range c.lan.members {
		if ip != c.ip {
			select {
			case other.queue <- memDatagram{append([]byte(nil), data...), c.ip}:
			default:
			}
		}
	}
	return nil
}
func (c *memPacket) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.lan.mu.Lock()
		if c.lan.members[c.ip] == c {
			delete(c.lan.members, c.ip)
		}
		c.lan.mu.Unlock()
	})
	return nil
}

// goProcess is a network half running as a goroutine.
type goProcess struct {
	cancel context.CancelFunc
	done   chan error
}

func (p *goProcess) Wait() error { err := <-p.done; p.done <- err; return err }
func (p *goProcess) Kill()       { p.cancel() }

// halves records every network half started for one agent.
type halves struct {
	mu   sync.Mutex
	all  []*goProcess
	logs bytes.Buffer
}

func (h *halves) Write(b []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.Write(b)
}

func (h *halves) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.all)
}

// inProcess starts network halves as goroutines with the given test network.
func (h *halves) inProcess(t *testing.T, opts Options) launcher {
	return func(_ context.Context, spec networkSpec, _ *privsep.Owner, helper, serve *os.File, _ func(string)) (netProcess, error) {
		helperLink, err := privsep.NewLink(helper)
		if err != nil {
			serve.Close()
			return nil, err
		}
		serveLink, err := privsep.NewLink(serve)
		if err != nil {
			helperLink.Close()
			return nil, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		p := &goProcess{cancel: cancel, done: make(chan error, 1)}
		go func() { p.done <- RunNetwork(ctx, spec, helperLink, serveLink, opts, h) }()
		h.mu.Lock()
		h.all = append(h.all, p)
		h.mu.Unlock()
		t.Cleanup(func() { cancel(); p.Wait() })
		return p, nil
	}
}

type splitNode struct {
	cfg *config.Config
	mu  sync.Mutex // guards ip and notices once the agent runs
	ip  netip.Addr
	// notices are the messages the agent sent to the MOS notification socket.
	notices []string
	halves  *halves
	run     *running
}

// setIP gives the server another LAN address, as a new DHCP lease would.
func (n *splitNode) setIP(ip netip.Addr) {
	n.mu.Lock()
	n.ip = ip
	n.mu.Unlock()
}

// noticed reports whether a notification containing part was sent, and how
// many such notifications there were.
func (n *splitNode) noticed(part string) (bool, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	count := 0
	for _, m := range n.notices {
		if strings.Contains(m, part) {
			count++
		}
	}
	return count > 0, count
}

func (n *splitNode) address() netip.Addr {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ip
}

func (n *splitNode) endpoint() string {
	return netip.AddrPortFrom(n.ip, federation.PeerPort).String()
}

// startSplit starts an agent in two halves on lan with address 10.0.0.<last>.
func startSplit(t *testing.T, lan *memLAN, last byte, prepare ...func(*config.Config)) *splitNode {
	t.Helper()
	return startSplitWithWindow(t, lan, last, true, prepare...)
}

func startSplitWithWindow(t *testing.T, lan *memLAN, last byte, open bool, prepare ...func(*config.Config)) *splitNode {
	t.Helper()
	cfg := testConfig(t)
	cfg.LAN = true
	for _, f := range prepare {
		f(cfg)
	}
	n := &splitNode{cfg: cfg, ip: netip.AddrFrom4([4]byte{10, 0, 0, last}), halves: &halves{}}
	routes := filepath.Join(filepath.Dir(cfg.StateDir), "route")
	testutil.WriteFile(t, routes, "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n"+
		"eth0\t00000000\t0100000A\t0003\t0\t0\t0\t00000000\n")
	network := &federation.Network{RoutePath: routes, Interfaces: func() ([]federation.NetInterface, error) {
		return []federation.NetInterface{{Name: "eth0", Index: 2, Prefixes: []netip.Prefix{netip.PrefixFrom(n.address(), 24)}}}, nil
	}}
	inner := Options{Network: network, Listen: lan.listen, Dial: lan.dial(n.ip), AddressCheck: 50 * time.Millisecond,
		OpenDiscovery: func(_ federation.NetInterface, local netip.Addr) (federation.PacketConn, error) {
			return lan.packetConn(local), nil
		}}
	socket := filepath.Join(filepath.Dir(cfg.StateDir), "n.sock")
	mosNotify, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mosNotify.Close() })
	go func() {
		for {
			conn, err := mosNotify.Accept()
			if err != nil {
				return
			}
			var m struct{ Message string }
			_ = json.NewDecoder(conn).Decode(&m)
			conn.Close()
			n.mu.Lock()
			n.notices = append(n.notices, m.Message)
			n.mu.Unlock()
		}
	}()
	n.run = start(t, cfg, Options{Split: true, Network: network, launch: n.halves.inProcess(t, inner), NotifySocket: socket, AlertInterval: 50 * time.Millisecond,
		// The main half must never touch the network: these would fail the test.
		Listen: func(string) (net.Listener, error) { t.Error("the main half listened"); return nil, net.ErrClosed },
		Dial: func(context.Context, string, string) (net.Conn, error) {
			t.Error("the main half dialled")
			return nil, net.ErrClosed
		},
		OpenDiscovery: func(federation.NetInterface, netip.Addr) (federation.PacketConn, error) {
			t.Error("the main half opened discovery")
			return nil, net.ErrClosed
		}})
	waitHealthy(t, cfg)
	waitFor(t, "cluster address chosen through the helper", func() bool {
		r, err := query(t, cfg)
		return err == nil && r.ClusterAddress == n.endpoint() && strings.HasPrefix(r.NetworkProcess, "running")
	})
	// The address is saved just before the listener opens; pairing needs both.
	waitFor(t, "the peer listener", func() bool {
		lan.mu.Lock()
		defer lan.mu.Unlock()
		return lan.listeners[n.endpoint()] != nil
	})
	if open {
		if _, err := local(t, cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

func local(t *testing.T, cfg *config.Config, method, path string, body any) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return health.RequestBody(ctx, cfg.SocketPath(), method, path, "", bytes.NewReader(raw))
}

func pairingView(t *testing.T, cfg *config.Config) (requests []federation.RequestView) {
	t.Helper()
	raw, err := local(t, cfg, http.MethodGet, "/pairing", nil)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Requests []federation.RequestView `json:"requests"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v.Requests
}

func pairSplit(t *testing.T, a, b *splitNode) {
	t.Helper()
	pairSummarySplit(t, a, b)
	allowSplitInventory(t, a, b)
}

func allowSplitInventory(t *testing.T, a, b *splitNode) {
	t.Helper()
	for _, p := range [][2]*splitNode{{a, b}, {b, a}} {
		dir := p[0].cfg.StateDir
		row, err := federation.AccessFor(dir, nodeID(t, p[1].cfg))
		if err != nil {
			t.Fatal(err)
		}
		row.Allow.Inventory = true
		if err = federation.SetAccess(dir, row); err != nil {
			t.Fatal(err)
		}
	}
}

func pairSummarySplit(t *testing.T, a, b *splitNode) {
	t.Helper()
	for _, n := range []*splitNode{a, b} {
		if federation.PairingLocked(n.cfg.StateDir) {
			if _, err := local(t, n.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": b.ip.String()}); err != nil {
		t.Fatal("request:", err)
	}
	var id string
	waitFor(t, "the request to arrive", func() bool {
		if rs := pairingView(t, b.cfg); len(rs) == 1 {
			id = rs[0].ID
		}
		return id != ""
	})
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "approve", "id": id}); err != nil {
		t.Fatal("approve:", err)
	}
	idA, errA := identity.Existing(a.cfg.StateDir)
	idB, errB := identity.Existing(b.cfg.StateDir)
	if errA != nil || errB != nil {
		t.Fatal("missing identity")
	}
	waitFor(t, "both registries", func() bool {
		pa, _ := federation.Peers(a.cfg.StateDir)
		pb, _ := federation.Peers(b.cfg.StateDir)
		return pa[idB.Fingerprint].NodeID == idB.NodeID && pb[idA.Fingerprint].NodeID == idA.NodeID
	})
	for _, n := range []*splitNode{a, b} {
		if !n.cfg.AcceptIntroductions {
			waitFor(t, "automatic lock after the direct link", func() bool {
				return federation.PairingLocked(n.cfg.StateDir) && federation.PairingLocked(n.cfg.NetDir())
			})
		}
	}
}

func nodeID(t *testing.T, cfg *config.Config) string {
	t.Helper()
	id, err := identity.Existing(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	return id.NodeID
}

// Two agents, each in two halves, find each other, pair with the six-digit
// code flow, and then exchange inventory, metrics and a control request. The
// main halves never touch the network, and the network halves' folders never
// hold the private key.
func TestSplitAgentsPairAndTalk(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSummarySplit(t, a, b)
	waitFor(t, "summary link before granting access", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/federation", nil)
		var rows []federation.Observation
		return err == nil && json.Unmarshal(raw, &rows) == nil && len(rows) == 1 && rows[0].Reachable && rows[0].Node != nil && rows[0].Node.Workloads.Status == "restricted"
	})
	if _, err := local(t, a.cfg, http.MethodPost, "/control", map[string]string{"node": nodeID(t, b.cfg), "operation": "status"}); err == nil {
		t.Fatal("paired peer read control details before access was granted")
	}
	allowSplitInventory(t, a, b)

	// Inventory of the other server, fetched by the network half.
	waitFor(t, "the peer to be reachable", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/federation", nil)
		var rows []federation.Observation
		return err == nil && json.Unmarshal(raw, &rows) == nil && len(rows) == 1 && rows[0].Reachable && rows[0].Node != nil && rows[0].Node.NodeID == nodeID(t, b.cfg)
	})
	// Metrics of both servers.
	waitFor(t, "metrics from both servers", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/metrics/cluster", nil)
		var m federation.ClusterMetrics
		return err == nil && json.Unmarshal(raw, &m) == nil && m.Ready && len(m.Nodes) == 2
	})
	// A control request: main half A -> network half A -> LAN -> network
	// half B -> helper -> main half B, and the answer all the way back.
	raw, err := local(t, a.cfg, http.MethodPost, "/control", map[string]string{"node": nodeID(t, b.cfg), "operation": "status"})
	if err != nil {
		t.Fatalf("control through both halves: %v (%s)", err, raw)
	}
	// The same request for a server that is not enrolled is refused locally.
	if _, err := local(t, a.cfg, http.MethodPost, "/control", map[string]string{"node": "6f1e2d3c-4b5a-4978-8695-a4b3c2d1e0f9", "operation": "status"}); err == nil {
		t.Fatal("a control request for an unknown server was sent")
	}

	for _, n := range []*splitNode{a, b} {
		entries, err := os.ReadDir(n.cfg.NetDir())
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
			if e.Name() == identity.KeyFile || e.Name() == identity.RecordFile {
				t.Fatalf("the network half's folder holds %s", e.Name())
			}
		}
		if !strings.Contains(strings.Join(names, " "), federation.RegistryFile) {
			t.Fatalf("the network half's folder has no registry copy: %v", names)
		}
		st, err := os.Stat(n.cfg.NetDir())
		if err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("working folder mode: %v %v", st.Mode(), err)
		}
	}
}

// The pairing lock belongs to the main half: the marker lives in the state
// directory, the network half only sees a copy, and a locked server refuses
// a pairing request.
func TestSplitPairingLockIsKeptByTheMainHalf(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	marker := filepath.Join(a.cfg.StateDir, federation.LockFile)
	copyOf := filepath.Join(a.cfg.NetDir(), federation.LockFile)
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "lock"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{marker, copyOf} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("no lock marker at %s: %v", path, err)
		}
	}
	// The network half cannot unlock: removing its own copy changes nothing
	// for the main half, which refuses to add a server while locked.
	if err := os.Remove(copyOf); err != nil {
		t.Fatal(err)
	}
	if !federation.PairingLocked(a.cfg.StateDir) {
		t.Fatal("the lock was lifted by removing the copy")
	}
	if _, err := local(t, a.cfg, http.MethodPost, "/peers/reload", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(copyOf); err != nil {
		t.Fatal("the copy was not restored from the main half's marker")
	}
	// A request from B is refused; nothing is enrolled on A.
	_, _ = local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": a.ip.String()})
	time.Sleep(300 * time.Millisecond)
	if rs := pairingView(t, a.cfg); len(rs) != 0 {
		t.Fatalf("a locked server took a request: %+v", rs)
	}
	if peers, _ := federation.Peers(a.cfg.StateDir); len(peers) != 0 {
		t.Fatal("a locked server enrolled a peer")
	}
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{marker, copyOf} {
		if federation.PairingLocked(filepath.Dir(path)) {
			t.Fatalf("pairing did not open at %s", path)
		}
	}
	mainPermit, err := os.ReadFile(marker)
	mirrorPermit, mirrorErr := os.ReadFile(copyOf)
	if err != nil || mirrorErr != nil || !bytes.Equal(mainPermit, mirrorPermit) {
		t.Fatal("deadlines differ")
	}
	_, _ = local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "cancel", "id": ""})
	pairSplit(t, b, a)
}

// When the network half dies the main half keeps answering, says so in its
// status, and starts a new one that picks up the registry and the waiting
// state again.
func TestSplitNetworkHalfIsRestarted(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	deadline := discoveryState(t, a.cfg).PairingUntil
	if deadline == "" {
		t.Fatal("no active enrollment window")
	}
	a.halves.all[0].Kill()
	waitFor(t, "the status to show the restart", func() bool {
		r, err := query(t, a.cfg)
		return err == nil && r.Status != "" && (r.NetworkProcess == "restarting" || a.halves.count() == 2)
	})
	// The local socket still answers while the network half is away.
	if _, err := query(t, a.cfg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a second network half", func() bool {
		r, err := query(t, a.cfg)
		return err == nil && a.halves.count() == 2 && strings.HasPrefix(r.NetworkProcess, "running")
	})
	if state := discoveryState(t, a.cfg); state.PairingUntil != deadline || state.PairingLocked {
		t.Fatal("child restart reset the enrollment window")
	}
	waitFor(t, "the peer to be reachable again", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/federation", nil)
		var rows []federation.Observation
		return err == nil && json.Unmarshal(raw, &rows) == nil && len(rows) == 1 && rows[0].Reachable
	})
	// Stopping the main half ends the network half.
	if err := a.run.stop(t); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waitDone(a.halves.all[1]):
	case <-time.After(5 * time.Second):
		t.Fatal("the network half outlived the main half")
	}
}

func waitDone(p *goProcess) <-chan struct{} {
	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	return done
}

// snapshot describes every file in dir: name, mode, owner, content hash.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := ""
		if st.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			sum = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		out[e.Name()] = fmt.Sprintf("%v uid=%d %s", st.Mode(), st.Sys().(*syscall.Stat_t).Uid, sum)
	}
	return out
}

// A state directory written by a single-process agent (0.9.14) is used as it
// is: same files, same owner, same modes, same content. Nothing is migrated,
// so an older version can read it again.
func TestSplitLeavesAnOlderStateDirectoryUnchanged(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	if err := b.run.stop(t); err != nil {
		t.Fatal(err)
	}
	if err := a.run.stop(t); err != nil {
		t.Fatal(err)
	}
	// Now a single-process agent owns the directory for a while, as 0.9.14 did.
	old := *a.cfg
	single := start(t, &old, Options{})
	waitHealthy(t, &old)
	if err := single.stop(t); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, a.cfg.StateDir)
	if _, ok := before[identity.KeyFile]; !ok || len(before) < 3 {
		t.Fatalf("fixture incomplete: %v", before)
	}
	halves := &halves{}
	again := start(t, &old, Options{Split: true, launch: halves.inProcess(t, Options{})})
	waitFor(t, "the network half", func() bool {
		r, err := query(t, &old)
		return err == nil && r.Status == health.StatusOK && strings.HasPrefix(r.NetworkProcess, "running")
	})
	if raw, err := local(t, &old, http.MethodGet, "/discovery", nil); err != nil || !strings.Contains(string(raw), `"servers"`) {
		t.Fatalf("discovery state: %v %s", err, raw)
	}
	if err := again.stop(t); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, a.cfg.StateDir)
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("the state directory changed:\nbefore %v\nafter  %v", before, after)
	}
	// And the single-process agent still starts on it.
	back := start(t, &old, Options{})
	waitHealthy(t, &old)
	if peers, err := federation.Peers(a.cfg.StateDir); err != nil || len(peers) != 1 {
		t.Fatalf("pairing lost: %v %v", peers, err)
	}
	if err := back.stop(t); err != nil {
		t.Fatal(err)
	}
}

// "privsep": false runs one process and says so; the default says how the
// network process runs.
func TestPrivsepSwitchIsShownInTheStatus(t *testing.T) {
	cfg := testConfig(t)
	cfg.Privsep = false
	r := start(t, cfg, Options{Split: cfg.Privsep})
	report := waitHealthy(t, cfg)
	if report.NetworkProcess != "off (single process)" || !strings.Contains(strings.Join(report.Warnings, "\n"), "Privilege separation is switched off") {
		t.Fatalf("status = %q, warnings = %v", report.NetworkProcess, report.Warnings)
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	// A test agent that was not asked to split reports nothing.
	plain := testConfig(t)
	start(t, plain, Options{})
	if report := waitHealthy(t, plain); report.NetworkProcess != "" {
		t.Fatalf("status = %q", report.NetworkProcess)
	}
}

// Before the node has an identity (the first pool is not mounted yet) the
// network half is already running, measures nothing itself, and local
// metrics still reach the page through it.
func TestSplitServesLocalMetricsBeforeIdentity(t *testing.T) {
	cfg := testConfig(t)
	cfg.StateDir = filepath.Join(cfg.PoolsRoot, "tank", "state")
	cfg.LogPool = "tank"
	halves := &halves{}
	start(t, cfg, Options{Split: true, launch: halves.inProcess(t, Options{}), InitialBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	waitFor(t, "the network half", func() bool {
		r, err := query(t, cfg)
		return err == nil && strings.HasPrefix(r.NetworkProcess, "running")
	})
	waitFor(t, "local metrics", func() bool {
		raw, err := local(t, cfg, http.MethodGet, "/metrics/local", nil)
		var m federation.NodeMetrics
		return err == nil && json.Unmarshal(raw, &m) == nil && m.Current != nil && m.Static != nil && m.Series != nil
	})
	if r, _ := query(t, cfg); r.NodeID != nil {
		t.Fatal("the fixture has an identity")
	}
}

// The page's explicit selection must reach the network process intact. A
// missing batch must never trigger the console's unrestricted "all".
func TestSplitPairSelected(t *testing.T) {
	lan := newMemLAN()
	a := startSplit(t, lan, 5)
	b := startSplit(t, lan, 6)
	c := startSplit(t, lan, 7)
	var state federation.State
	waitFor(t, "two unpaired servers", func() bool {
		raw, err := local(t, a.cfg, http.MethodPost, "/discovery/query", map[string]string{})
		return err == nil && json.Unmarshal(raw, &state) == nil && len(state.Servers) == 2
	})
	var selected federation.PairTarget
	for _, row := range state.Servers {
		if strings.HasPrefix(row.Endpoint, b.ip.String()+":") {
			selected = federation.PairTarget{Hostname: row.Hostname, Fingerprint: row.Fingerprint, Endpoint: row.Endpoint}
		}
	}
	if selected.Fingerprint == "" {
		t.Fatal("missing target")
	}
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", federation.PairAction{Action: "selected"}); err == nil {
		t.Fatal("empty selection accepted")
	}
	raw, err := local(t, a.cfg, http.MethodPost, "/pair", federation.PairAction{Action: "selected", Targets: []federation.PairTarget{selected}})
	var result federation.AllResult
	if err != nil || json.Unmarshal(raw, &result) != nil || len(result.Requested) != 1 || result.Requested[0].Fingerprint != selected.Fingerprint || len(result.Failed) != 0 {
		t.Fatalf("unexpected result: requested %d, failed %d, error %v", len(result.Requested), len(result.Failed), err)
	}
	if len(pairingView(t, b.cfg)) != 1 || len(pairingView(t, c.cfg)) != 0 {
		t.Fatal("request went to the wrong set")
	}
	for _, n := range []*splitNode{a, b} {
		raw, err := local(t, n.cfg, http.MethodGet, "/discovery/servers", nil)
		var list federation.ServerList
		if err != nil || json.Unmarshal(raw, &list) != nil || n == a && len(list.Servers) != 2 {
			t.Fatal("missing server list")
		}
		for _, private := range []string{result.Requested[0].Code, result.Requested[0].ID, `"requests"`, `"outgoing"`, `"events"`, `"code"`, `"request_id"`} {
			if strings.Contains(string(raw), private) {
				t.Fatal("comparison data included with advertisements")
			}
		}
	}
}

func TestSplitClosedUntilAdministratorOpensPairing(t *testing.T) {
	lan := newMemLAN()
	a := startSplitWithWindow(t, lan, 5, false)
	b := startSplitWithWindow(t, lan, 6, false)
	state := discoveryState(t, a.cfg)
	if !state.PairingLocked || state.PairingUntil != "" || state.PairingWindowMinutes != 10 || len(state.Servers) > 0 {
		t.Fatal("default enrollment status")
	}
	for _, n := range []*splitNode{a, b} {
		if _, err := local(t, n.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
			t.Fatal(err)
		}
		open := discoveryState(t, n.cfg)
		if open.PairingSecondsLeft == nil || *open.PairingSecondsLeft > 600 || *open.PairingSecondsLeft < 540 {
			t.Fatal("missing or invalid relative deadline")
		}
		end, err := time.Parse(time.RFC3339, open.PairingUntil)
		if err != nil || time.Until(end) > 10*time.Minute || time.Until(end) < 9*time.Minute {
			t.Fatal("bad enrollment deadline", err)
		}
	}
	waitFor(t, "announce after unlock", func() bool {
		return len(discoveryState(t, a.cfg).Servers) == 1 && len(discoveryState(t, b.cfg).Servers) == 1
	})
	pairSplit(t, a, b)
}
