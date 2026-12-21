package federation

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

// See docs/PAIRING.md for the protocol.
const (
	discoverProtocol = "mos-nodecontrol/discover/1"
	maxPacket        = 1200
	maxFound         = 64
	foundLifetime    = 100 * time.Second
	clockWindow      = 10 * time.Minute
	replyInterval    = 2 * time.Second
	scanInterval     = time.Minute
	scanWorkers      = 32
	scanConnect      = 400 * time.Millisecond
	scanMaxBits      = 22
)

// GroupAddress is the organization-local multicast group (RFC 2365).
var GroupAddress = netip.AddrFrom4([4]byte{239, 255, 90, 43})

// signed wraps a JSON body with an Ed25519 signature over its exact bytes.
type signed struct {
	Body      []byte `json:"body"`
	Signature []byte `json:"signature"`
}

func seal(key ed25519.PrivateKey, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(signed{body, ed25519.Sign(key, body)})
}

// sealWith is seal with the signature made through k.
func sealWith(k Keys, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	signature, err := k.Sign(body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(signed{body, signature})
}

type announcement struct {
	Proto         string `json:"proto"`
	Type          string `json:"type"`
	NodeID        string `json:"node_id"`
	Hostname      string `json:"hostname"`
	Endpoint      string `json:"endpoint"`
	Fingerprint   string `json:"fingerprint"`
	PublicKey     []byte `json:"public_key"`
	PluginVersion string `json:"plugin_version"`
	Issued        int64  `json:"issued"`
	Nonce         []byte `json:"nonce"`
}

// Found is one server heard on the LAN. Everything in it is public.
type Found struct {
	NodeID        string    `json:"node_id"`
	Hostname      string    `json:"hostname"`
	Endpoint      string    `json:"endpoint"`
	Fingerprint   string    `json:"fingerprint"`
	PluginVersion string    `json:"plugin_version"`
	Heard         time.Time `json:"heard"`
	Scan          bool      `json:"scan"`
	ClockDiffers  bool      `json:"clock_differs"`
}

// Host names from other servers are shown to administrators and put into
// notifications, so only plain host-name characters are accepted: nothing
// that could read as a sentence or an instruction.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func cleanHostname(name string) bool { return hostPattern.MatchString(name) }

// CleanHostname reports whether a host name received from another server
// may be shown.
func CleanHostname(name string) bool { return cleanHostname(name) }

// displayHostname makes this server's own name fit that rule.
func displayHostname(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case b.Len() >= 64:
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "mos"
	}
	return b.String()
}

// verifyAnnouncement checks everything about a signed announcement that does
// not depend on how it arrived. The caller checks the source address.
func verifyAnnouncement(raw []byte, self *identity.Identity, now time.Time) (Found, error) {
	bad := errors.New("invalid announcement")
	var env signed
	var a announcement
	if len(raw) > maxPacket || json.Unmarshal(raw, &env) != nil || json.Unmarshal(env.Body, &a) != nil {
		return Found{}, bad
	}
	if a.Proto != discoverProtocol || a.Type != "announce" || len(a.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(a.PublicKey, env.Body, env.Signature) {
		return Found{}, bad
	}
	pin := sha256.Sum256(a.PublicKey)
	if hex.EncodeToString(pin[:]) != a.Fingerprint || !nodePattern.MatchString(a.NodeID) ||
		a.NodeID == self.NodeID || a.Fingerprint == self.Fingerprint ||
		LANEndpoint(a.Endpoint) != nil || !cleanHostname(a.Hostname) || len(a.PluginVersion) > 32 || !cleanHostname(a.PluginVersion) {
		return Found{}, bad
	}
	skew := now.Sub(time.Unix(a.Issued, 0))
	return Found{NodeID: a.NodeID, Hostname: a.Hostname, Endpoint: a.Endpoint, Fingerprint: a.Fingerprint,
		PluginVersion: a.PluginVersion, Heard: now, ClockDiffers: skew > clockWindow || skew < -clockWindow}, nil
}

// PacketConn is the multicast socket pair behind discovery. Tests supply an
// in-memory one; the agent uses UDP (see multicast.go).
type PacketConn interface {
	// Receive blocks for the next packet and returns its source address.
	Receive(buf []byte) (int, netip.Addr, error)
	// Send transmits one packet to the group.
	Send(packet []byte) error
	Close() error
}

// Discovery announces this node on the LAN and remembers the announcements
// of others. It holds no trust: pairing authenticates separately.
type Discovery struct {
	// Open creates the socket for the cluster address. Interval and Jitter
	// pace announcements. All are set before Reload.
	Open     func(iface NetInterface, local netip.Addr) (PacketConn, error)
	Interval time.Duration
	Jitter   time.Duration
	Now      func() time.Time
	Log      func(msg string, args ...any)
	// Base bounds a network scan; the agent sets it to its own lifetime.
	Base context.Context

	o *Overview

	run     sync.Mutex // serializes Reload and Stop
	address string
	cancel  context.CancelFunc
	done    chan struct{}

	mu        sync.Mutex
	state     string
	problem   string
	found     map[string]Found
	conn      PacketConn
	prefix    netip.Prefix
	lastReply time.Time
	lastQuery time.Time
	scanning  bool
	lastScan  time.Time
	scanFound int
	scans     sync.WaitGroup
	moves     sync.WaitGroup // checks of a paired server's new address
}

func NewDiscovery(o *Overview) *Discovery {
	return &Discovery{Open: openMulticast, Interval: 30 * time.Second, Jitter: 5 * time.Second, Now: time.Now,
		Log: func(string, ...any) {}, Base: context.Background(), o: o, state: "off", found: map[string]Found{}}
}

// Stop ends announcements and waits for the workers, including a running scan.
func (d *Discovery) Stop() {
	d.run.Lock()
	defer d.run.Unlock()
	d.stop("off")
	d.scans.Wait()
	d.moves.Wait()
}

func (d *Discovery) stop(state string) {
	if d.cancel != nil {
		d.cancel()
		<-d.done
		d.cancel = nil
	}
	d.address = ""
	d.mu.Lock()
	d.state, d.problem = state, ""
	d.mu.Unlock()
}

// Reload starts announcing on the cluster address, or stops when there is
// none or discovery is disabled. Calling it again with the same address is free.
func (d *Discovery) Reload(ctx context.Context, address string, enabled bool) {
	d.run.Lock()
	defer d.run.Unlock()
	if !enabled {
		d.stop("disabled")
		return
	}
	if address != "" && address == d.address && ctx.Err() == nil {
		return
	}
	d.stop("off")
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ctx.Err() != nil {
		return
	}
	if !ap.Addr().Is4() {
		d.mu.Lock()
		d.state, d.problem = "unavailable", "announcements need an IPv4 cluster address; use Pair by address"
		d.mu.Unlock()
		return
	}
	run, cancel := context.WithCancel(ctx)
	d.address, d.cancel, d.done = address, cancel, make(chan struct{})
	go d.serve(run, ap.Addr())
}

func (d *Discovery) serve(ctx context.Context, local netip.Addr) {
	defer close(d.done)
	wait := time.Second
	for ctx.Err() == nil {
		conn, prefix, err := d.open(local)
		if err == nil {
			d.mu.Lock()
			d.conn, d.prefix, d.state, d.problem = conn, prefix, "on", ""
			d.mu.Unlock()
			d.loop(ctx, conn)
			d.mu.Lock()
			d.conn = nil
			d.mu.Unlock()
			return
		}
		d.mu.Lock()
		changed := d.problem != err.Error()
		d.state, d.problem = "error", err.Error()
		d.mu.Unlock()
		if changed {
			d.Log("LAN discovery unavailable", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(time.Minute, wait*2)
	}
}

func (d *Discovery) open(local netip.Addr) (PacketConn, netip.Prefix, error) {
	iface, prefix, err := d.o.Net.Subnet(local)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	conn, err := d.Open(iface, local)
	return conn, prefix, err
}

func (d *Discovery) loop(ctx context.Context, conn PacketConn) {
	received := make(chan struct{})
	go func() {
		defer close(received)
		buf := make([]byte, maxPacket+1)
		var window time.Time
		var count int
		for {
			n, src, err := conn.Receive(buf)
			if err != nil {
				return
			}
			// Bound the work a flood can cause: 50 packets a second.
			now := d.Now()
			if now.Sub(window) >= time.Second {
				window, count = now, 0
			}
			if count++; count > 50 {
				continue
			}
			d.receive(buf[:n], src)
		}
	}()
	_ = d.announce()
	for {
		pause := d.Interval
		if d.Jitter > 0 {
			pause += time.Duration(mathrand.Int64N(int64(2*d.Jitter))) - d.Jitter
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			<-received
			return
		case <-received:
			_ = conn.Close()
			return
		case <-time.After(pause):
			_ = d.announce()
		}
	}
}

// Announcement returns this node's signed announcement. It is the multicast
// packet and the answer to GET /v1/pair/hello.
func (o *Overview) Announcement(now time.Time) ([]byte, error) {
	// Cover periodic sends, refresh replies and the HTTP discovery endpoint.
	// Direct endpoint notices between enrolled peers use a different route.
	if PairingLocked(o.dir) {
		return nil, errLocked
	}
	address := o.Address()
	if LANEndpoint(address) != nil {
		return nil, errors.New("no cluster address")
	}
	id, err := o.keys().Signing()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return sealWith(o.keys(), announcement{discoverProtocol, "announce", id.NodeID, displayHostname(o.report().Hostname), address,
		id.Fingerprint, id.PublicKey, version.Version, now.Unix(), nonce})
}

func (d *Discovery) announce() error {
	packet, err := d.o.Announcement(d.Now())
	if err != nil {
		return err
	}
	d.mu.Lock()
	conn := d.conn
	d.mu.Unlock()
	if conn == nil || len(packet) > maxPacket {
		return errors.New("discovery is not running")
	}
	if PairingLocked(d.o.dir) {
		return errLocked
	}
	return conn.Send(packet)
}

// Query asks the other servers to announce themselves now.
func (d *Discovery) Query() error {
	if PairingLocked(d.o.dir) {
		return errLocked
	}
	d.mu.Lock()
	conn, now := d.conn, d.Now()
	recent := now.Sub(d.lastQuery) < replyInterval
	if conn != nil && !recent {
		d.lastQuery = now
	}
	d.mu.Unlock()
	if conn == nil {
		return errors.New("discovery is not running")
	}
	if recent {
		return nil
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	packet, err := json.Marshal(map[string]any{"proto": discoverProtocol, "type": "query", "nonce": nonce})
	if err != nil {
		return err
	}
	if PairingLocked(d.o.dir) {
		return errLocked
	}
	return conn.Send(packet)
}

func (d *Discovery) receive(packet []byte, src netip.Addr) {
	if len(packet) > maxPacket || PairingLocked(d.o.dir) {
		return
	}
	var kind struct {
		Proto, Type string
		Body        []byte
	}
	if json.Unmarshal(packet, &kind) != nil {
		return
	}
	now := d.Now()
	if kind.Body == nil {
		if kind.Proto != discoverProtocol || kind.Type != "query" {
			return
		}
		d.mu.Lock()
		reply := now.Sub(d.lastReply) >= replyInterval
		if reply {
			d.lastReply = now
		}
		d.mu.Unlock()
		if reply {
			_ = d.announce()
		}
		return
	}
	self, err := d.o.keys().Public()
	if err != nil {
		return
	}
	found, err := verifyAnnouncement(packet, self, now)
	if err != nil {
		return
	}
	endpoint, _ := netip.ParseAddrPort(found.Endpoint)
	d.mu.Lock()
	local := d.prefix
	d.mu.Unlock()
	if endpoint.Addr() != src.Unmap() || !local.Contains(endpoint.Addr()) {
		return
	}
	d.store(found)
	// A paired server announcing from another address than the registry
	// holds: check the new address and, if it is really there, record it.
	d.o.endpointHeard(found, now, func(work func(context.Context)) {
		d.moves.Add(1)
		go func() {
			defer d.moves.Done()
			ctx, cancel := context.WithTimeout(d.Base, 10*time.Second)
			defer cancel()
			work(ctx)
		}()
	})
}

func (d *Discovery) store(f Found) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.prune(f.Heard) {
		return false
	}
	old, known := d.found[f.Fingerprint]
	if !known && len(d.found) >= maxFound {
		return false
	}
	// "Found by scan" stays only while the server has never been heard announcing.
	f.Scan = f.Scan && (!known || old.Scan)
	d.found[f.Fingerprint] = f
	return true
}

func (d *Discovery) prune(now time.Time) bool {
	if PairingLocked(d.o.dir) {
		clear(d.found)
		return false
	}
	for pin, f := range d.found {
		if now.Sub(f.Heard) >= foundLifetime {
			delete(d.found, pin)
		}
	}
	return true
}

// List returns the servers heard recently, by host name.
func (d *Discovery) List() []Found {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prune(d.Now())
	out := make([]Found, 0, len(d.found))
	for _, f := range d.found {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hostname != out[j].Hostname {
			return out[i].Hostname < out[j].Hostname
		}
		return out[i].Fingerprint < out[j].Fingerprint
	})
	return out
}

func (d *Discovery) lookup(pin string) (Found, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prune(d.Now())
	f, ok := d.found[pin]
	return f, ok
}

// DiscoveryStatus is the public summary of the discovery service.
type DiscoveryStatus struct {
	State     string `json:"state"` // on | off | disabled | error | unavailable
	Error     string `json:"error,omitempty"`
	PeersSeen int    `json:"peers_seen"`
}

func (d *Discovery) Status() DiscoveryStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prune(d.Now())
	return DiscoveryStatus{d.state, d.problem, len(d.found)}
}

// ScanStatus describes the on-demand network scan.
type ScanStatus struct {
	Running bool   `json:"running"`
	Last    string `json:"last,omitempty"`
	Found   int    `json:"found"`
}

func (d *Discovery) ScanStatus() ScanStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := ScanStatus{Running: d.scanning, Found: d.scanFound}
	if !d.lastScan.IsZero() {
		s.Last = d.lastScan.UTC().Format(time.RFC3339)
	}
	return s
}

// dialer returns how pairing and scanning reach another server. Outgoing
// connections leave from the cluster address, because the receiver compares
// the source address with the announced endpoint.
func (o *Overview) dialer() func(context.Context, string, string) (net.Conn, error) {
	if o.dial != nil {
		return o.dial
	}
	d := &net.Dialer{}
	if ap, err := netip.ParseAddrPort(o.Address()); err == nil {
		d.LocalAddr = &net.TCPAddr{IP: ap.Addr().AsSlice()}
	}
	return d.DialContext
}

// hello fetches and verifies the signed announcement of the server at
// endpoint. A nonempty pin must match its key.
func (o *Overview) hello(ctx context.Context, endpoint, pin string, connect time.Duration) (Found, error) {
	found, _, err := o.helloName(ctx, endpoint, pin, connect)
	return found, err
}

// helloName is hello that also returns the node ID named in the server's TLS
// certificate (its common name).
func (o *Overview) helloName(ctx context.Context, endpoint, pin string, connect time.Duration) (Found, string, error) {
	target, err := netip.ParseAddrPort(endpoint)
	if err != nil || LANEndpoint(endpoint) != nil {
		return Found{}, "", errors.New("expected a private LAN address")
	}
	self, err := o.keys().Public()
	if err != nil {
		return Found{}, "", err
	}
	c, err := o.pairTLS(pin)
	if err != nil {
		return Found{}, "", err
	}
	dial := o.dialer()
	client := http.Client{Transport: &http.Transport{TLSClientConfig: c, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if connect > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, connect)
				defer cancel()
			}
			return dial(ctx, network, addr)
		}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+endpoint+"/v1/pair/hello", nil)
	if err != nil {
		return Found{}, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Found{}, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return Found{}, "", errLocked
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPacket+1))
	if err != nil || resp.StatusCode != http.StatusOK {
		return Found{}, "", errors.New("no announcement")
	}
	found, err := verifyAnnouncement(raw, self, time.Now())
	if err != nil {
		return Found{}, "", err
	}
	announced, _ := netip.ParseAddrPort(found.Endpoint)
	key, _, name, err := peerKey(resp.TLS)
	if err != nil || key != found.Fingerprint || announced.Addr() != target.Addr() {
		return Found{}, "", errors.New("announcement does not match the server that sent it")
	}
	return found, name, nil
}

func peerKey(cs *tls.ConnectionState) (string, ed25519.PublicKey, string, error) {
	if cs == nil {
		return "", nil, "", errors.New("mutual TLS required")
	}
	return certificatePin(cs.PeerCertificates, time.Now())
}

// StartScan begins one sweep of the cluster address's subnet in the
// background. It refuses to run more than once a minute.
func (d *Discovery) StartScan() error {
	if PairingLocked(d.o.dir) {
		return errLocked
	}
	ctx := d.Base
	ap, err := netip.ParseAddrPort(d.o.Address())
	if err != nil || !ap.Addr().Is4() {
		return errors.New("Scan network needs an IPv4 cluster address. Use Pair by address instead.")
	}
	_, prefix, err := d.o.Net.Subnet(ap.Addr())
	if err != nil {
		return err
	}
	if prefix.Bits() < scanMaxBits {
		prefix = netip.PrefixFrom(ap.Addr(), scanMaxBits).Masked()
	}
	d.mu.Lock()
	now := d.Now()
	if d.scanning || (!d.lastScan.IsZero() && now.Sub(d.lastScan) < scanInterval) {
		d.mu.Unlock()
		return errors.New("A scan ran less than a minute ago. Wait a minute, then choose Scan network again.")
	}
	d.scanning, d.lastScan, d.scanFound = true, now, 0
	d.scans.Add(1)
	d.mu.Unlock()
	go func() {
		defer d.scans.Done()
		found := d.sweep(ctx, prefix, ap)
		d.mu.Lock()
		d.scanning, d.scanFound = false, found
		d.mu.Unlock()
		d.Log("network scan finished", "found", found)
	}()
	return nil
}

func (d *Discovery) sweep(ctx context.Context, prefix netip.Prefix, self netip.AddrPort) int {
	hosts := make(chan netip.Addr)
	var wg sync.WaitGroup
	var mu sync.Mutex
	found := 0
	for range scanWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for host := range hosts {
				if PairingLocked(d.o.dir) {
					continue // drain the queue without contacting another address
				}
				one, cancel := context.WithTimeout(ctx, 3*time.Second)
				f, err := d.o.hello(one, netip.AddrPortFrom(host, self.Port()).String(), "", scanConnect)
				cancel()
				if err != nil {
					continue
				}
				f.Scan, f.Heard = true, d.Now()
				if d.store(f) {
					mu.Lock()
					found++
					mu.Unlock()
				}
			}
		}()
	}
	last := lastAddress(prefix)
feed:
	for host := prefix.Addr().Next(); host.IsValid() && prefix.Contains(host) && host != last; host = host.Next() {
		if PairingLocked(d.o.dir) {
			break
		}
		if host == self.Addr() {
			continue
		}
		select {
		case hosts <- host:
		case <-ctx.Done():
			break feed
		}
	}
	close(hosts)
	wg.Wait()
	return found
}

// lastAddress is the broadcast address of an IPv4 prefix.
func lastAddress(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	for bit := p.Bits(); bit < 32; bit++ {
		b[bit/8] |= 1 << (7 - bit%8)
	}
	return netip.AddrFrom4(b)
}
