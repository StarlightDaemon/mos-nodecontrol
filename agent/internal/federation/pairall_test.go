package federation

import (
	"strings"
	"testing"
)

// cluster starts the named servers on one in-memory LAN and waits until each
// lists all the others.
func cluster(t *testing.T, l *fakeLAN, names ...string) []*lanNode {
	t.Helper()
	var nodes []*lanNode
	for i, name := range names {
		n := newLANNode(t, l, name, byte(5+i)).start()
		n.announce()
		nodes = append(nodes, n)
	}
	hear(t, nodes...)
	return nodes
}

func hear(t *testing.T, nodes ...*lanNode) {
	t.Helper()
	// Queries and replies are rate-limited (one per two seconds), so keep
	// asking until everyone has answered.
	eventually(t, "every server to list the others", func() bool {
		for _, n := range nodes {
			_ = n.view.Discovery.Query()
		}
		for _, n := range nodes {
			if len(n.view.Discovery.List()) != len(nodes)-1 {
				return false
			}
		}
		return true
	})
}

func (n *lanNode) pairAll() AllResult {
	n.t.Helper()
	res, err := n.view.PairAll(bg)
	if err != nil {
		n.t.Fatal(err)
	}
	return res
}

// approveFrom approves the request from `from` after checking that the code
// equals the one `from` shows.
func (n *lanNode) approveFrom(from *lanNode, code string) {
	n.t.Helper()
	for _, r := range n.waiting() {
		if r.Fingerprint == from.id.Fingerprint && r.State == "pending" {
			if r.Code != code {
				n.t.Fatalf("%s shows code %q for %s, which shows %q", n.name, r.Code, from.name, code)
			}
			if err := n.view.Pair.Approve(r.ID); err != nil {
				n.t.Fatal(err)
			}
			return
		}
	}
	n.t.Fatalf("%s has no request from %s", n.name, from.name)
}

func meshed(t *testing.T, nodes ...*lanNode) {
	t.Helper()
	eventually(t, "every server to be linked with every other and no request left", func() bool {
		for _, n := range nodes {
			if len(n.peers()) != len(nodes)-1 || len(n.outgoing()) != 0 {
				return false
			}
			for _, r := range n.waiting() {
				if r.State == "pending" || r.State == "approved" {
					return false
				}
			}
		}
		return true
	})
}

func TestPairAllThenOneApprovalPerServer(t *testing.T) {
	nodes := cluster(t, newLAN(), "nas-a", "nas-b", "nas-c", "nas-d")
	a := nodes[0]
	res := a.pairAll()
	if len(res.Requested) != 3 || len(res.Failed) != 0 {
		t.Fatalf("requested %d, failed %v", len(res.Requested), res.Failed)
	}
	codes := map[string]string{}
	for _, r := range res.Requested {
		codes[r.Fingerprint] = r.Code
	}
	if codes[nodes[1].id.Fingerprint] == codes[nodes[2].id.Fingerprint] && codes[nodes[2].id.Fingerprint] == codes[nodes[3].id.Fingerprint] {
		t.Fatal("every server got the same code; each must mix in its own random value")
	}
	// A second click sends nothing new: every server already has a request.
	if _, err := a.view.PairAll(bg); err == nil || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("second Pair all: %v", err)
	}
	for _, n := range nodes[1:] {
		eventually(t, "the request to arrive", func() bool { return len(n.waiting()) == 1 })
		n.approveFrom(a, codes[n.id.Fingerprint])
	}
	meshed(t, nodes...)
}

func TestPairAllFromAMemberReachesOnlyTheNewServer(t *testing.T) {
	l := newLAN()
	nodes := cluster(t, l, "nas-a", "nas-b", "nas-c")
	a := nodes[0]
	for _, r := range a.pairAll().Requested {
		for _, n := range nodes[1:] {
			if n.id.Fingerprint == r.Fingerprint {
				eventually(t, "the request to arrive", func() bool { return len(n.waiting()) == 1 })
				n.approveFrom(a, r.Code)
			}
		}
	}
	meshed(t, nodes...)

	e := newLANNode(t, l, "nas-e", 20).start()
	e.announce()
	all := append(nodes, e)
	hear(t, all...)
	res := nodes[1].pairAll() // from another member, not the one that started the cluster
	if len(res.Requested) != 1 || res.Requested[0].Fingerprint != e.id.Fingerprint {
		t.Fatalf("a member's Pair all asked %v", res.Requested)
	}
	eventually(t, "the request to arrive", func() bool { return len(e.waiting()) == 1 })
	e.approveFrom(nodes[1], res.Requested[0].Code)
	// nas-b introduces the newcomer to its peers nas-a and nas-c.
	meshed(t, all...)
}

func TestPairAllFromTheNewcomerNeedsOneApproval(t *testing.T) {
	l := newLAN()
	nodes := cluster(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	first := a.pairAll().Requested[0]
	eventually(t, "the request to arrive", func() bool { return len(b.waiting()) == 1 })
	b.approveFrom(a, first.Code)
	meshed(t, a, b)

	c := newLANNode(t, l, "nas-c", 20).start()
	c.announce()
	hear(t, a, b, c)
	res := c.pairAll()
	if len(res.Requested) != 2 {
		t.Fatalf("the newcomer asked %d servers", len(res.Requested))
	}
	var codeA string
	for _, r := range res.Requested {
		if r.Fingerprint == a.id.Fingerprint {
			codeA = r.Code
		}
	}
	eventually(t, "both requests to arrive", func() bool { return len(a.waiting()) == 1 && len(b.waiting()) == 1 })
	a.approveFrom(c, codeA)
	// nas-a introduces nas-c and nas-b; the request still waiting on nas-b
	// closes by itself on both sides.
	meshed(t, a, b, c)
	if !b.said("already linked") {
		t.Error("nas-b did not say why the request disappeared")
	}
	if c.peers()[b.id.Fingerprint].IntroducedBy != a.id.Fingerprint {
		t.Error("nas-b was not added via nas-a")
	}
}

func TestPairAllWithNothingToPair(t *testing.T) {
	a := newLANNode(t, newLAN(), "nas-a", 5).start()
	a.announce()
	if _, err := a.view.PairAll(bg); err == nil || !strings.Contains(err.Error(), "Scan network") {
		t.Fatalf("got %v", err)
	}
}

// A name is a display hint. Only a reviewed identity at its reviewed
// address should get a request, even if the list changes in the meantime.
func TestPairSelectedSnapshot(t *testing.T) {
	lan := newLAN()
	nodes := cluster(t, lan, "source", "same-name", "same-name")
	a, b, c := nodes[0], nodes[1], nodes[2]
	bTarget := PairTarget{b.id.Fingerprint, b.endpoint, b.name}
	cTarget := PairTarget{c.id.Fingerprint, c.endpoint, c.name}
	for name, selection := range map[string][]PairTarget{
		"missing":           nil,
		"empty":             {},
		"repeated":          {bTarget, bTarget},
		"too many":          make([]PairTarget, maxOutbound+1),
		"same address":      {bTarget, {cTarget.Fingerprint, bTarget.Endpoint, cTarget.Hostname}},
		"different address": {bTarget, {cTarget.Fingerprint, ep4(88), cTarget.Hostname}},
		"different key":     {bTarget, {strings.Repeat("0", 64), cTarget.Endpoint, cTarget.Hostname}},
		"different name":    {bTarget, {cTarget.Fingerprint, cTarget.Endpoint, "replacement"}},
	} {
		calls := lan.dials.Load()
		if _, err := a.view.PairSelected(bg, selection); err == nil || calls != lan.dials.Load() {
			t.Fatalf("%s: invalid selection contacted a server or was accepted: %v", name, err)
		}
	}
	d := newLANNode(t, lan, "late", 8).start()
	d.announce()
	hear(t, a, b, c, d)
	result, err := a.view.PairSelected(bg, []PairTarget{bTarget, cTarget})
	if err != nil || len(result.Requested) != 2 || len(result.Failed) != 0 || len(d.waiting()) != 0 || len(b.waiting()) != 1 || len(c.waiting()) != 1 {
		t.Fatalf("selected %d, failed %d: %v", len(result.Requested), len(result.Failed), err)
	}
	if _, err := a.view.PairSelected(bg, []PairTarget{bTarget, {d.id.Fingerprint, d.endpoint, d.name}}); err == nil || len(d.waiting()) != 0 {
		t.Fatal("already pending selection sent another request")
	}
}

func TestDirectPairingDoesNotIntroduceOtherMembersByDefault(t *testing.T) {
	lan := newLAN()
	a := newLANNode(t, lan, "a", 5)
	b := newLANNode(t, lan, "b", 6)
	c := newLANNode(t, lan, "c", 7)
	// B and C would accept an introduction from A. A must never send it
	// unless its own administrator has opted in.
	a.view.Pair.AcceptIntroductions = NewPairing(a.view).AcceptIntroductions
	if a.view.Pair.AcceptIntroductions {
		t.Fatal("implicit introduction policy")
	}
	a.start()
	b.start()
	c.start()
	pair(t, a, b)
	if a.view.Pair.Locked() {
		a.lock(false)
	}
	pair(t, a, c)
	a.stop()
	if _, ok := b.peers()[c.id.Fingerprint]; ok {
		t.Fatal("B learned C without opt-in")
	}
	if _, ok := c.peers()[b.id.Fingerprint]; ok {
		t.Fatal("C learned B without opt-in")
	}
}
