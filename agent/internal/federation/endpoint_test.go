package federation

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// move gives a stopped or running node a new LAN address and starts it
// again there, as after a new DHCP lease and a restart of the agent.
func (n *lanNode) move(last byte) {
	n.t.Helper()
	if n.stop != nil {
		n.stop()
	}
	n.ip, n.endpoint = ip4(last), ep4(last)
	n.build()
	n.start()
}

func (n *lanNode) endpointOf(other *lanNode) string {
	n.t.Helper()
	return n.peers()[other.id.Fingerprint].Endpoint
}

// tellAs posts an address notice to `to` with from's enrolled identity and
// returns the status and body.
func tellAs(t *testing.T, from, to *lanNode, body string) (int, string) {
	t.Helper()
	client, err := from.view.peerClient(Peer{NodeID: to.id.NodeID, Fingerprint: to.id.Fingerprint, Endpoint: to.endpoint})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Post("https://"+to.endpoint+"/v1/peers/endpoint", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(raw))
}

func notice(endpoint string) string { return `{"endpoint":"` + endpoint + `"}` }

// A paired server that comes back at another address tells the others, and
// they keep working with it without pairing again.
func TestMovedServerTellsItsPeers(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, a, b)
	pair(t, c, b)
	eventually(t, "the three to be linked", func() bool { return linked(a, c) })
	before := map[*lanNode]Peer{a: a.peers()[b.id.Fingerprint], c: c.peers()[b.id.Fingerprint]}

	b.move(77)
	if pending := b.view.TellEndpoint(bg); pending != 0 {
		t.Fatalf("%d servers were not told", pending)
	}
	for _, n := range []*lanNode{a, c} {
		after, want := n.peers()[b.id.Fingerprint], before[n]
		want.Endpoint = ep4(77)
		if after != want {
			t.Fatalf("%s holds %+v", n.name, after)
		}
		if _, _, err := n.view.reach(bg, after); err != nil {
			t.Fatalf("%s cannot reach the moved server: %v", n.name, err)
		}
	}
	if len(a.peers()) != 2 || len(c.peers()) != 2 {
		t.Fatal("a notice changed how many servers are enrolled")
	}
	// Everyone has acknowledged: nothing is sent again.
	dials := l.dials.Load()
	if pending := b.view.TellEndpoint(bg); pending != 0 || l.dials.Load() != dials {
		t.Fatalf("told again: pending %d, %d new connections", pending, l.dials.Load()-dials)
	}
	// The same address once more is not a change.
	if status, body := tellAs(t, b, a, notice(ep4(77))); status != http.StatusOK || !strings.Contains(body, "unchanged") {
		t.Fatalf("repeat: %d %s", status, body)
	}
}

// The receiver changes nothing unless the pinned server itself answers at
// the new address, inside the receiver's own network.
func TestAddressNoticeIsVerified(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, a, b)
	a.view.ep.pause = time.Nanosecond
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"nobody listens there":       {notice(ep4(99)), http.StatusConflict},
		"another server lives there": {notice(c.endpoint), http.StatusConflict},
		"the receiver's own address": {notice(a.endpoint), http.StatusUnprocessableEntity},
		"another private network":    {notice(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 9, 9, 9}), PeerPort).String()), http.StatusUnprocessableEntity},
		"a public address":           {notice("203.0.113.9:9443"), http.StatusUnprocessableEntity},
		"a host name":                {notice("nas-b.example:9443"), http.StatusUnprocessableEntity},
		"no port":                    {notice("10.0.0.77"), http.StatusUnprocessableEntity},
		"an unknown field":           {`{"endpoint":"` + ep4(77) + `","node_id":"` + c.id.NodeID + `"}`, http.StatusBadRequest},
		"not JSON":                   {"endpoint=" + ep4(77), http.StatusBadRequest},
		"too long":                   {notice(strings.Repeat("1", 400)), http.StatusBadRequest},
	} {
		if status, body := tellAs(t, b, a, tc.body); status != tc.status {
			t.Errorf("%s: answered %d %s, want %d", name, status, body, tc.status)
		}
		if got := a.endpointOf(b); got != b.endpoint {
			t.Fatalf("%s: the registry now says %s", name, got)
		}
	}
	// A server that is not paired cannot use the route at all.
	conf, err := c.view.pairTLS(a.id.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	stranger := &http.Client{Transport: &http.Transport{TLSClientConfig: conf, DialContext: c.view.dial, DisableKeepAlives: true}}
	resp, err := stranger.Post("https://"+a.endpoint+"/v1/peers/endpoint", "application/json", strings.NewReader(notice(ep4(78))))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an unpaired server was answered %d", resp.StatusCode)
	}
	if len(a.peers()) != 1 {
		t.Fatal("the registry grew")
	}
}

// Attempts are paced for each paired server, so a server that keeps sending
// notices cannot make this one connect out again and again.
func TestAddressNoticesArePaced(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	// Seed the same two pinned identities without launching the background
	// pairing acknowledgement. Its retries would also count as LAN dials.
	for from, to := range map[*lanNode]*lanNode{a: b, b: a} {
		if err := enrollPeer(from.dir, Peer{NodeID: to.id.NodeID, Fingerprint: to.id.Fingerprint, Endpoint: to.endpoint}); err != nil {
			t.Fatal(err)
		}
	}
	before := l.dials.Load()
	if status, _ := tellAs(t, b, a, notice(ep4(99))); status != http.StatusConflict {
		t.Fatalf("first attempt answered %d", status)
	}
	dials := l.dials.Load()
	if got := dials - before; got != 2 {
		t.Fatalf("first notice made %d connections, want the request and one verification", got)
	}
	if status, _ := tellAs(t, b, a, notice(ep4(98))); status != http.StatusTooManyRequests {
		t.Fatalf("second attempt answered %d", status)
	}
	if got := l.dials.Load() - dials; got != 1 {
		t.Fatalf("paced notice made %d connections, want only the request", got)
	}
}

// A locked server takes no new servers, but a paired one may still report a
// new address: nobody joins and no key changes (D-028).
func TestLockedServerFollowsAnAddressChange(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	pair(t, a, b)
	a.lock(true)
	b.lock(true)
	b.move(77)
	if pending := b.view.TellEndpoint(bg); pending != 0 || a.endpointOf(b) != ep4(77) {
		t.Fatalf("pending %d, registry %s", pending, a.endpointOf(b))
	}
}

// When the moved server cannot reach anyone itself (here: it was not told
// to), the others still learn the address from its signed announcement, and
// only by connecting back to it. A replayed old announcement changes nothing.
func TestAnnouncementFromANewAddressIsFollowed(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	pair(t, a, b)
	a.view.ep.pause = time.Nanosecond
	a.announce()
	b.announce()
	old, err := b.view.Announcement(b.now())
	if err != nil {
		t.Fatal(err)
	}
	oldIP := b.ip

	b.move(77)
	b.announce()
	eventually(t, "nas-a to follow the announcement", func() bool { return a.endpointOf(b) == ep4(77) })

	// The old announcement again, from the old address: its signature is
	// still good, but nobody with that key answers there.
	replay := l.packetConn(oldIP)
	defer replay.Close()
	if err := replay.Send(old); err != nil {
		t.Fatal(err)
	}
	// And once more with a listener at the old address that is not nas-b.
	impostor := newLANNode(t, l, "nas-x", 6).start()
	_ = impostor
	if err := replay.Send(old); err != nil {
		t.Fatal(err)
	}
	a.view.Discovery.Stop() // waits for every check that was started
	if got := a.endpointOf(b); got != ep4(77) {
		t.Fatalf("a replayed announcement moved the server to %s", got)
	}
	if len(a.peers()) != 1 {
		t.Fatal("the registry grew")
	}
}

// An announcement signed by another key never moves an enrolled server, even
// when it claims that server's node ID.
func TestAnnouncementWithAnotherKeyIsIgnored(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	pair(t, a, b)
	a.view.ep.pause = time.Nanosecond
	a.announce()
	thief := newLANNode(t, l, "nas-b", 66).start()
	thief.id.NodeID = b.id.NodeID // claims to be nas-b; its key is its own
	found := Found{NodeID: b.id.NodeID, Fingerprint: thief.id.Fingerprint, Endpoint: thief.endpoint}
	ran := false
	a.view.endpointHeard(found, time.Now(), func(func(context.Context)) { ran = true })
	if ran || a.endpointOf(b) != b.endpoint || len(a.peers()) != 1 {
		t.Fatal("an unknown key was considered for an enrolled server")
	}
	// The right key with another node ID is ignored too.
	found = Found{NodeID: a.id.NodeID, Fingerprint: b.id.Fingerprint, Endpoint: ep4(67)}
	a.view.endpointHeard(found, time.Now(), func(func(context.Context)) { ran = true })
	if ran {
		t.Fatal("a different node ID was considered")
	}
}

// A paired server on a version without the route answers 404: that counts
// as told, because nothing more can be done from here. One that is offline
// stays on the list.
func TestTellingOlderAndOfflineServers(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, a, b)
	pair(t, a, c)
	eventually(t, "the three to be linked", func() bool { return linked(b, c) })
	b.stop()
	var asked bytes.Buffer
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		asked.WriteString(r.Method + " " + r.URL.Path + "\n")
		http.NotFound(w, r)
	})
	c.stop()
	a.move(55)
	if pending := a.view.TellEndpoint(bg); pending != 1 {
		t.Fatalf("pending = %d, want 1 (the offline server)", pending)
	}
	if asked.String() != "POST /v1/peers/endpoint\n" {
		t.Fatalf("the older server was asked: %q", asked.String())
	}
	c.start()
	if pending := a.view.TellEndpoint(bg); pending != 0 || c.endpointOf(a) != ep4(55) {
		t.Fatalf("after it came back: pending %d, registry %s", pending, c.endpointOf(a))
	}
	if asked.String() != "POST /v1/peers/endpoint\n" {
		t.Fatal("the older server was asked a second time")
	}
}

// The registry change itself: only an enrolled key with its node ID, only a
// private address, and nothing else about the entry changes.
func TestMoveEndpointInTheRegistry(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	pair(t, a, b)
	reg := FileRegistry{Dir: a.dir}
	pin, node := b.id.Fingerprint, b.id.NodeID
	if changed, err := reg.MoveEndpoint(pin, node, b.endpoint); changed || err != nil {
		t.Fatalf("same address: %v %v", changed, err)
	}
	for name, try := range map[string][3]string{
		"unknown key":    {strings.Repeat("ab", 32), node, ep4(9)},
		"other node ID":  {pin, a.id.NodeID, ep4(9)},
		"public address": {pin, node, "203.0.113.9:9443"},
		"empty":          {pin, node, ""},
	} {
		if changed, err := reg.MoveEndpoint(try[0], try[1], try[2]); changed || err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	before := a.peers()[pin]
	if changed, err := reg.MoveEndpoint(pin, node, ep4(9)); !changed || err != nil {
		t.Fatalf("move: %v %v", changed, err)
	}
	after := a.peers()[pin]
	before.Endpoint = ep4(9)
	if after != before || len(a.peers()) != 1 {
		t.Fatalf("entry is now %+v", after)
	}
}

// Follow: a paired server takes a new address only when it has lost the
// saved one and there is exactly one clear answer.
func TestFollowReplacesALostAddressOfAPairedServer(t *testing.T) {
	dir := testutil.TempDir(t)
	here := fakeNetwork(t, viaEth0, NetInterface{Name: "eth0", Prefixes: []netip.Prefix{lan(5)}})
	if got, err := here.AutoSelect(dir, ""); err != nil || got != ep4(5) {
		t.Fatal(got, err)
	}
	moved := fakeNetwork(t, viaEth0, NetInterface{Name: "eth0", Prefixes: []netip.Prefix{lan(44)}})
	// Without peers this is AutoSelect's work, not Follow's.
	if got, err := moved.Follow(dir); got != "" || err != nil {
		t.Fatalf("followed without peers: %q %v", got, err)
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := enrollPeer(dir, Peer{NodeID: "6f1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e6f", Fingerprint: strings.Repeat("ab", 32), Endpoint: ep4(9)}); err != nil {
		t.Fatal(err)
	}
	if lost, _ := here.Lost(dir); lost {
		t.Fatal("an assigned address was reported lost")
	}
	if got, err := here.Follow(dir); got != "" || err != nil || ListenAddress(dir, "") != ep4(5) {
		t.Fatalf("an address this server still has was replaced: %q %v", got, err)
	}
	two := fakeNetwork(t, viaEth0, NetInterface{Name: "eth0", Prefixes: []netip.Prefix{lan(44), lan(45)}})
	if got, err := two.Follow(dir); got != "" || err != nil || ListenAddress(dir, "") != ep4(5) {
		t.Fatalf("an unclear answer was taken: %q %v", got, err)
	}
	if lost, _ := moved.Lost(dir); !lost {
		t.Fatal("a lost address was not noticed")
	}
	if got, err := moved.Follow(dir); got != ep4(44) || err != nil || ListenAddress(dir, "") != ep4(44) {
		t.Fatalf("follow = %q %v", got, err)
	}
	if got, _ := moved.Follow(dir); got != "" {
		t.Fatal("followed twice")
	}
}

const viaEth0 = "eth0\t00000000\t0100000A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
