package federation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// fakeLAN is an in-memory network segment: TCP connections are pipes that
// carry the caller's address, and multicast is a fan-out between members.
// Nothing here opens a socket.
type fakeLAN struct {
	mu        sync.Mutex
	listeners map[string]*memListener
	members   map[netip.Addr]*memPacket
	multicast bool
	dials     atomic.Int64 // connection attempts, for tests that count them
}

func newLAN() *fakeLAN {
	return &fakeLAN{listeners: map[string]*memListener{}, members: map[netip.Addr]*memPacket{}, multicast: true}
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

func (l *fakeLAN) listen(endpoint string) *memListener {
	ap := netip.MustParseAddrPort(endpoint)
	ln := &memListener{conns: make(chan net.Conn), closed: make(chan struct{}), addr: net.TCPAddrFromAddrPort(ap)}
	l.mu.Lock()
	l.listeners[endpoint] = ln
	l.mu.Unlock()
	return ln
}

func (l *fakeLAN) dial(from netip.Addr) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		l.dials.Add(1)
		l.mu.Lock()
		ln := l.listeners[addr]
		l.mu.Unlock()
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

type packet struct {
	data []byte
	src  netip.Addr
}
type memPacket struct {
	lan    *fakeLAN
	ip     netip.Addr
	queue  chan packet
	closed chan struct{}
	once   sync.Once
}

func (l *fakeLAN) packetConn(ip netip.Addr) *memPacket {
	c := &memPacket{lan: l, ip: ip, queue: make(chan packet, 256), closed: make(chan struct{})}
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
	if !c.lan.multicast {
		return nil // a switch that drops multicast
	}
	for ip, other := range c.lan.members {
		if ip != c.ip {
			select {
			case other.queue <- packet{append([]byte(nil), data...), c.ip}:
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

// lanNode is one in-process agent on the fake LAN.
type lanNode struct {
	t        *testing.T
	lan      *fakeLAN
	name     string
	dir      string
	ip       netip.Addr
	endpoint string
	id       *identity.Identity
	view     *Overview
	offset   atomic.Int64 // clock offset in nanoseconds
	notes    chan string
	stop     func()
}

func (n *lanNode) now() time.Time { return time.Now().Add(time.Duration(n.offset.Load())) }

// newLANNode creates a node with an identity and a cluster address. It does
// not listen or announce until start.
func newLANNode(t *testing.T, l *fakeLAN, name string, last byte) *lanNode {
	t.Helper()
	n := &lanNode{t: t, lan: l, name: name, dir: filepath.Join(testutil.TempDir(t), "s"), ip: ip4(last), endpoint: ep4(last), notes: make(chan string, 16)}
	var err error
	if n.id, _, err = identity.LoadOrCreate(n.dir); err != nil {
		t.Fatal(err)
	}
	if err := SetPairingLock(n.dir, false); err != nil {
		t.Fatal(err)
	}
	n.build()
	t.Cleanup(func() {
		if n.stop != nil {
			n.stop()
		}
	})
	return n
}

func (n *lanNode) build() {
	n.view = NewOverview(n.dir, func() health.Report {
		return health.Report{NodeID: &n.id.NodeID, Hostname: n.name, PluginVersion: "0.9.9", Status: "ok"}
	})
	n.view.Net = Network{Interfaces: func() ([]NetInterface, error) {
		return []NetInterface{{Name: "eth0", Index: 2, Prefixes: []netip.Prefix{netip.PrefixFrom(n.ip, 24)}}}, nil
	}}
	n.view.Address = func() string { return n.endpoint }
	n.view.dial = n.lan.dial(n.ip)
	p := NewPairing(n.view)
	// These protocol fixtures exercise the explicitly enabled mesh.
	p.AcceptIntroductions = true
	p.Now, p.PollInterval, p.RetryInterval, p.Retries = n.now, 10*time.Millisecond, 20*time.Millisecond, 4
	p.Notify = func(_, message string) {
		select {
		case n.notes <- message:
		default:
		}
	}
	n.view.Pair = p
	d := NewDiscovery(n.view)
	d.Now, d.Interval, d.Jitter = n.now, time.Hour, 0
	d.Open = func(_ NetInterface, local netip.Addr) (PacketConn, error) { return n.lan.packetConn(local), nil }
	n.view.Discovery = d
}

// start serves the peer listener and resumes saved pairing requests.
func (n *lanNode) start() *lanNode {
	n.t.Helper()
	c, err := NewTLS(n.dir, "")
	if err != nil {
		n.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ln := n.lan.listen(n.endpoint)
	done := make(chan error, 1)
	view := n.view
	go func() { done <- serve(ctx, ln, c, view.PeerHandler()) }()
	view.Pair.Start(ctx)
	n.stop = func() {
		cancel()
		view.Discovery.Stop()
		view.Pair.Wait()
		if err := <-done; err != nil {
			n.t.Error(err)
		}
		n.stop = nil
	}
	return n
}

// restart simulates an agent restart: all memory is lost, the disk is kept.
func (n *lanNode) restart() {
	n.stop()
	n.build()
	n.start()
}

func (n *lanNode) announce() {
	n.t.Helper()
	n.view.Discovery.Reload(context.Background(), n.endpoint, true)
	eventually(n.t, "discovery to start", func() bool { return n.view.Discovery.Status().State == "on" })
}

func (n *lanNode) peers() map[string]Peer {
	n.t.Helper()
	peers, err := Peers(n.dir)
	if err != nil {
		n.t.Fatal(err)
	}
	return peers
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// rawCall sends one request with from's certificate, without the checks the
// real client makes, so tests can send what an attacker would.
func rawCall(t *testing.T, from, to *lanNode, method, path string, body []byte) (int, []byte) {
	t.Helper()
	c, err := NewPairTLS(from.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: from.lan.dial(from.ip), DisableKeepAlives: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status, raw, _, err := exchange(ctx, client, method, "https://"+to.endpoint+path, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, raw
}
