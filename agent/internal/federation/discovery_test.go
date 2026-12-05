package federation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func hostnames(n *lanNode) map[string]Found {
	out := map[string]Found{}
	for _, f := range n.view.Discovery.List() {
		out[f.Hostname] = f
	}
	return out
}

func TestThreeNodesDiscoverEachOther(t *testing.T) {
	l := newLAN()
	nodes := []*lanNode{newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)}
	for _, n := range nodes {
		n.view.Discovery.Interval = 30 * time.Millisecond
		n.start().announce()
	}
	for _, n := range nodes {
		eventually(t, n.name+" to list the other two", func() bool { return len(n.view.Discovery.List()) == 2 })
		seen := hostnames(n)
		for _, other := range nodes {
			f, ok := seen[other.name]
			if other == n && ok || other != n && (!ok || f.Endpoint != other.endpoint || f.Fingerprint != other.id.Fingerprint || f.Scan) {
				t.Fatalf("%s lists %v", n.name, seen)
			}
		}
		if s := n.view.Discovery.Status(); s.State != "on" || s.PeersSeen != 2 {
			t.Fatalf("status = %+v", s)
		}
	}
}

func TestRefreshQueryIsAnswered(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)
	// With an hour between announcements, the late joiner hears nobody
	// until it asks.
	a.start().announce()
	b.start().announce()
	eventually(t, "the first two to meet", func() bool { return len(a.view.Discovery.List()) == 1 })
	c.start().announce()
	if len(c.view.Discovery.List()) != 0 {
		t.Fatal("heard an announcement that was never sent")
	}
	asked := time.Now()
	if err := c.view.Discovery.Query(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "answers to the query", func() bool { return len(c.view.Discovery.List()) == 2 })
	if time.Since(asked) > 2*time.Second {
		t.Fatal("answers took longer than two seconds")
	}
	// A second query inside the reply interval is not sent, and a flood of
	// queries gets one reply per interval.
	before := len(l.members[c.ip].queue)
	for range 20 {
		l.members[a.ip].queue <- packet{mustJSON(t, map[string]any{"proto": discoverProtocol, "type": "query", "nonce": []byte("x")}), b.ip}
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(l.members[c.ip].queue) - before; got > 1 {
		t.Fatalf("%d replies to a query flood", got)
	}
	// Disabled discovery neither sends nor receives.
	c.view.Discovery.Reload(context.Background(), c.endpoint, false)
	if s := c.view.Discovery.Status(); s.State != "disabled" || c.view.Discovery.Query() == nil {
		t.Fatalf("disabled discovery still running: %+v", s)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestScanFindsServersWithoutMulticast(t *testing.T) {
	l := newLAN()
	l.multicast = false
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	a.announce()
	b.announce()
	c.view.Discovery.Reload(context.Background(), c.endpoint, false) // discovery off on nas-c: it still answers a scan
	time.Sleep(30 * time.Millisecond)
	if len(a.view.Discovery.List()) != 0 {
		t.Fatal("multicast was not dropped")
	}
	if err := a.view.Discovery.StartScan(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the scan to finish", func() bool { return !a.view.Discovery.ScanStatus().Running })
	seen := hostnames(a)
	if len(seen) != 2 || !seen["nas-b"].Scan || !seen["nas-c"].Scan || seen["nas-c"].Fingerprint != c.id.Fingerprint || a.view.Discovery.ScanStatus().Found != 2 {
		t.Fatalf("scan found %v", seen)
	}
	if a.view.Discovery.StartScan(context.Background()) == nil {
		t.Fatal("second scan allowed inside a minute")
	}
	a.offset.Store(int64(61 * time.Second))
	if err := a.view.Discovery.StartScan(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second scan to finish", func() bool { return !a.view.Discovery.ScanStatus().Running })
	// A wide subnet is scanned only around the cluster address.
	if last := lastAddress(netip.PrefixFrom(ip4(0), 22)); last != netip.AddrFrom4([4]byte{10, 0, 3, 255}) {
		t.Fatal("wrong broadcast address", last)
	}
}

// forge builds an announcement the way an attacker on the LAN could.
func forge(t *testing.T, key ed25519.PrivateKey, edit func(*announcement)) []byte {
	t.Helper()
	public := key.Public().(ed25519.PublicKey)
	pin := sha256.Sum256(public)
	a := announcement{discoverProtocol, "announce", "6f1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e6f", "nas-x", ep4(9), hex.EncodeToString(pin[:]), public, "0.9.9", time.Now().Unix(), []byte("0123456789abcdef")}
	if edit != nil {
		edit(&a)
	}
	raw, err := seal(key, a)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestForgedAnnouncementsAreDropped(t *testing.T) {
	l := newLAN()
	a := newLANNode(t, l, "nas-a", 5).start()
	a.announce()
	eventually(t, "discovery to start", func() bool { return a.view.Discovery.Status().State == "on" })
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	d := a.view.Discovery
	src := ip4(9)
	public := netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, 9}), PeerPort)
	elsewhere := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 1, 9}), PeerPort)
	wrongSignature := forge(t, key, nil)
	var env signed
	_ = json.Unmarshal(wrongSignature, &env)
	env.Signature[0] ^= 1
	wrongSignature = mustJSON(t, env)
	for name, tc := range map[string]struct {
		raw []byte
		src netip.Addr
	}{
		"wrong signature":    {wrongSignature, src},
		"signed by another":  {mustJSON(t, signed{env.Body, ed25519.Sign(other, env.Body)}), src},
		"wrong fingerprint":  {forge(t, key, func(a *announcement) { a.Fingerprint = a.Fingerprint[1:] + "0" }), src},
		"source differs":     {forge(t, key, nil), ip4(10)},
		"public endpoint":    {forge(t, key, func(a *announcement) { a.Endpoint = public.String() }), public.Addr()},
		"other subnet":       {forge(t, key, func(a *announcement) { a.Endpoint = elsewhere.String() }), elsewhere.Addr()},
		"oversize":           {forge(t, key, func(a *announcement) { a.Nonce = bytes.Repeat([]byte{1}, 900) }), src},
		"host name too long": {forge(t, key, func(a *announcement) { a.Hostname = string(bytes.Repeat([]byte{'a'}, 65)) }), src},
		"control characters": {forge(t, key, func(a *announcement) { a.Hostname = "nas\x1b[2J" }), src},
		"bad node ID":        {forge(t, key, func(a *announcement) { a.NodeID = "not-a-uuid" }), src},
		"own node ID":        {forge(t, key, func(a *announcement) { a.NodeID = a.NodeID[:0] + aID(t, d) }), src},
		"wrong protocol":     {forge(t, key, func(a *announcement) { a.Proto = "mos-nodecontrol/discover/2" }), src},
		"host name endpoint": {forge(t, key, func(a *announcement) { a.Endpoint = "nas-x.example:9443" }), src},
		"not JSON":           {[]byte("hello"), src},
	} {
		d.receive(tc.raw, tc.src)
		if got := d.List(); len(got) != 0 {
			t.Fatalf("%s: accepted %v", name, got)
		}
	}
	d.receive(forge(t, key, nil), src)
	if got := d.List(); len(got) != 1 || got[0].Hostname != "nas-x" || got[0].ClockDiffers {
		t.Fatalf("valid announcement not listed: %v", got)
	}
	// A wrong clock is shown, not hidden, and cannot be paired.
	_, late, _ := ed25519.GenerateKey(rand.Reader)
	d.receive(forge(t, late, func(a *announcement) {
		a.NodeID, a.Endpoint, a.Issued = "7a1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e6f", ep4(11), time.Now().Add(-11*time.Minute).Unix()
	}), ip4(11))
	// The same node ID under a second key: both are flagged.
	d.receive(forge(t, other, func(a *announcement) { a.Endpoint = ep4(12) }), ip4(12))
	states := map[string]string{}
	for _, s := range a.view.State("0.9.9").Servers {
		states[s.Endpoint] = s.State
	}
	if states[ep4(9)] != "key_changed" || states[ep4(12)] != "key_changed" || states[ep4(11)] != "clock" {
		t.Fatalf("states = %v", states)
	}
	// Entries expire 100 seconds after they were last heard.
	a.offset.Store(int64(101 * time.Second))
	if got := d.List(); len(got) != 0 {
		t.Fatalf("stale entries kept: %v", got)
	}
	// The cache is bounded.
	for i := range maxFound + 8 {
		_, k, _ := ed25519.GenerateKey(rand.Reader)
		host := byte(20 + i)
		d.receive(forge(t, k, func(a *announcement) {
			a.NodeID = "8b1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e" + hex.EncodeToString([]byte{host})
			a.Endpoint, a.Issued = ep4(host), a.Issued+101
		}), ip4(host))
	}
	if got := len(d.List()); got != maxFound {
		t.Fatalf("cache holds %d entries", got)
	}
}

func aID(t *testing.T, d *Discovery) string {
	t.Helper()
	id, err := identity.Existing(d.o.dir)
	if err != nil {
		t.Fatal(err)
	}
	return id.NodeID
}

func TestHelloMustMatchTheServer(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	ctx := context.Background()
	if f, err := a.view.hello(ctx, b.endpoint, "", 0); err != nil || f.Fingerprint != b.id.Fingerprint || f.Hostname != "nas-b" {
		t.Fatalf("hello = %+v, %v", f, err)
	}
	if _, err := a.view.hello(ctx, b.endpoint, a.id.Fingerprint, 0); err == nil {
		t.Fatal("hello accepted the wrong key")
	}
	// nas-b claims an address it was not reached at.
	b.view.Address = func() string { return ep4(77) }
	if _, err := a.view.hello(ctx, b.endpoint, "", 0); err == nil {
		t.Fatal("hello accepted another server's address")
	}
	if _, err := a.view.hello(ctx, "203.0.113.9:9443", "", 0); err == nil {
		t.Fatal("hello dialled a public address")
	}
	_ = testutil.TempDir
}
