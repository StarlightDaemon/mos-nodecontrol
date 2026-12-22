package federation

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func (n *lanNode) lock(on bool) {
	n.t.Helper()
	if err := n.view.Pair.SetLocked(bg, on); err != nil {
		n.t.Fatal(err)
	}
}

func TestLockedServerRefusesRequestsAndSurvivesRestart(t *testing.T) {
	l := newLAN()
	a := newLANNode(t, l, "nas-a", 5).start()
	b := newLANNode(t, l, "nas-b", 6).start()
	b.lock(true)
	b.restart() // the lock is on disk, not in memory
	if !b.view.State("0.9.9").PairingLocked {
		t.Fatal("the lock did not survive a restart")
	}
	_, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, "")
	if err == nil || !strings.Contains(err.Error(), "pairing is locked there") {
		t.Fatalf("request to a locked server: %v", err)
	}
	if len(b.inbound()) != 0 || len(a.outgoing()) != 0 {
		t.Fatal("a refused request left something waiting")
	}
	// A locked server starts nothing itself either.
	if _, err := b.view.Pair.Request(bg, a.id.Fingerprint, a.endpoint, ""); !errors.Is(err, errLocked) {
		t.Fatalf("locked server's own request: %v", err)
	}
	if _, err := b.view.PairAll(bg); !errors.Is(err, errLocked) {
		t.Fatalf("locked server's Pair all: %v", err)
	}
	b.lock(false)
	b.resetRate()
	out := a.request(b)
	eventually(t, "the request to arrive after unlocking", func() bool { return len(b.waiting()) == 1 })
	b.approveFrom(a, out.Code)
	meshed(t, a, b)
}

func TestLockingClosesWaitingRequestsInBothDirections(t *testing.T) {
	l := newLAN()
	a := newLANNode(t, l, "nas-a", 5).start()
	b := newLANNode(t, l, "nas-b", 6).start()
	c := newLANNode(t, l, "nas-c", 7).start()
	a.request(b) // waiting on nas-b
	b.request(c) // nas-b's own request, waiting on nas-c
	eventually(t, "both requests to arrive", func() bool { return len(b.waiting()) == 1 && len(c.waiting()) == 1 })
	id := b.waiting()[0].ID
	b.lock(true)
	if len(b.waiting()) != 0 || len(b.outgoing()) != 0 {
		t.Fatal("locking left requests on the locked server")
	}
	if err := b.view.Pair.Approve(id); !errors.Is(err, errLocked) {
		t.Fatalf("approve while locked: %v", err)
	}
	eventually(t, "nas-a to learn that nas-b locked pairing", func() bool { return len(a.outgoing()) == 0 && a.said("locked pairing") })
	eventually(t, "nas-b's own request to be withdrawn on nas-c", func() bool { return len(c.waiting()) == 0 })
	if len(a.peers())+len(b.peers())+len(c.peers()) != 0 {
		t.Fatal("something was paired")
	}
}

func TestLockedServerRefusesIntroductionsAndKeepsItsLinks(t *testing.T) {
	l := newLAN()
	a := newLANNode(t, l, "nas-a", 5).start()
	b := newLANNode(t, l, "nas-b", 6).start()
	c := newLANNode(t, l, "nas-c", 7).start()
	out := b.request(a)
	eventually(t, "the request to arrive", func() bool { return len(a.waiting()) == 1 })
	a.approveFrom(b, out.Code)
	meshed(t, a, b)
	b.lock(true)

	out = c.request(a)
	eventually(t, "the request to arrive", func() bool {
		for _, r := range a.waiting() {
			if r.Fingerprint == c.id.Fingerprint {
				return true
			}
		}
		return false
	})
	a.approveFrom(c, out.Code)
	eventually(t, "nas-a to report the refused introduction", func() bool { return a.said("did not accept an automatic link") })
	eventually(t, "nas-b to say why", func() bool { return b.said("Pairing is locked here") })
	if _, linked := b.peers()[c.id.Fingerprint]; linked {
		t.Fatal("a locked server accepted an introduction")
	}
	eventually(t, "nas-c to end up without nas-b", func() bool { _, linked := c.peers()[b.id.Fingerprint]; return !linked && len(c.peers()) == 1 })
	// The link nas-b already had still works: enrolled routes are not locked.
	if status, _ := rawCall(t, a, b, "GET", "/v1/node", nil); status != 200 {
		t.Fatalf("an existing peer got status %d from a locked server", status)
	}
}

// Closing enrollment suppresses public discovery even after a restart.
// A direct request to the remembered address gets no identifying payload.
func TestLockMakesEnrollmentPrivate(t *testing.T) {
	l := newLAN()
	a := newLANNode(t, l, "nas-a", 5).start()
	b := newLANNode(t, l, "nas-b", 6).start()
	b.lock(true)
	b.restart()
	observer := l.packetConn(a.ip)
	defer observer.Close()
	b.announce()
	d := b.view.Discovery
	announcement, err := a.view.Announcement(a.now())
	if err != nil {
		t.Fatal(err)
	}
	d.receive(announcement, a.ip)
	if len(d.List()) != 0 {
		t.Fatal("closed enrollment learned a candidate")
	}
	if err := d.announce(); !errors.Is(err, errLocked) {
		t.Fatalf("announcement while locked: %v", err)
	}
	if err := d.Query(); !errors.Is(err, errLocked) {
		t.Fatalf("query while locked: %v", err)
	}
	if err := d.StartScan(); !errors.Is(err, errLocked) {
		t.Fatalf("scan while locked: %v", err)
	}
	d.receive(mustJSON(t, map[string]any{"proto": discoverProtocol, "type": "query"}), a.ip)
	if status, body := rawCall(t, a, b, "GET", "/v1/pair/hello", nil); status != 403 || strings.Contains(string(body), b.id.NodeID) || strings.Contains(string(body), b.name) {
		t.Fatalf("locked hello: status %d, %d bytes", status, len(body))
	}
	if len(observer.queue) != 0 {
		t.Fatal("locked server emitted a discovery packet")
	}
	b.lock(false)
	if err := d.announce(); err != nil || len(observer.queue) == 0 {
		t.Fatalf("unlock did not resume announcements: %v", err)
	}
	if _, err := a.view.hello(bg, b.endpoint, "", 0); err != nil {
		t.Fatalf("unlocked hello: %v", err)
	}
}

// The legacy invitation commands and the final registry write have to
// honor the same boundary as the page, including requests begun earlier.
func TestLockCoversInvitationsAndRegistryAdds(t *testing.T) {
	a, b := newNode(t, 1), newNode(t, 2)
	now := time.Now()
	inv, err := Invite(a.dir, a.endpoint, b.id.Fingerprint, now)
	if err != nil {
		t.Fatal(err)
	}
	window := PairingWindowID(b.dir)
	if err = SetPairingLock(b.dir, true); err != nil {
		t.Fatal(err)
	}
	if _, err = Invite(b.dir, b.endpoint, a.id.Fingerprint, now); !errors.Is(err, errLocked) {
		t.Errorf("invite: %v", err)
	}
	for _, fn := range []func(string, string, string, time.Time) error{Accept, AcceptMatching} {
		if err = fn(b.dir, a.id.Fingerprint, inv, now); !errors.Is(err, errLocked) {
			t.Errorf("accept: %v", err)
		}
	}
	reg := FileRegistry{Dir: b.dir}
	p := Peer{Fingerprint: a.id.Fingerprint, NodeID: a.id.NodeID, Endpoint: a.endpoint}
	if err = reg.Add(p, window); !errors.Is(err, errLocked) {
		t.Errorf("registry add: %v", err)
	}
	if peers, e := Peers(b.dir); e != nil || len(peers) != 0 {
		t.Fatal("a locked server gained a peer")
	}
	if err = SetPairingLock(b.dir, false); err != nil {
		t.Fatal(err)
	}
	if err = Accept(b.dir, a.id.Fingerprint, inv, now); err != nil {
		t.Fatal("lock refusal consumed an invitation:", err)
	}
	if err = SetPairingLock(b.dir, true); err != nil {
		t.Fatal(err)
	}
	if err = Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal("cannot revoke while locked:", err)
	}
}
