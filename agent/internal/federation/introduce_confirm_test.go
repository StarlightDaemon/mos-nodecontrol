package federation

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

// An introduced server's node ID is tied to its key only after that server
// confirms both itself (HARDENING H1).

func introBody(t *testing.T, nodeID string, keyOf *lanNode, endpoint string) []byte {
	t.Helper()
	return mustJSON(t, introduction{Peer: Peer{NodeID: nodeID, Fingerprint: keyOf.id.Fingerprint, Endpoint: endpoint}, PublicKey: keyOf.id.PublicKey, Hostname: "nas-x"})
}

func notBound(t *testing.T, n *lanNode, nodeID string) {
	t.Helper()
	if pin, err := NodeKey(n.dir, nodeID); err != nil || pin != "" {
		t.Fatalf("node ID %s tied to %q on %s (%v)", nodeID, pin, n.name, err)
	}
}

func TestIntroductionOfAnotherServersIDIsRefusedAndTheRealServerCanStillLink(t *testing.T) {
	l := newLAN()
	b := newLANNode(t, l, "nas-b", 6)
	logB := withActivity(b) // before start: the listener reads it
	b.start()
	a, c, d := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-c", 7).start(), newLANNode(t, l, "nas-d", 8).start()
	pair(t, b, a)
	// nas-a turns hostile and names nas-c's node ID, which nas-b has not
	// enrolled, with a key it holds (nas-d's here).
	for name, c_ := range map[string]struct {
		body   []byte
		reason string
	}{
		"at the key holder's own address": {introBody(t, c.id.NodeID, d, d.endpoint), "(it answered with another server ID)"},
		"at the real server's address":    {introBody(t, c.id.NodeID, d, c.endpoint), "(it did not answer with the introduced key)"},
		"at an address nobody answers":    {introBody(t, c.id.NodeID, d, ep4(40)), "(it did not answer with the introduced key)"},
		"at the introducer's address":     {introBody(t, c.id.NodeID, d, netip.AddrPortFrom(ip4(5), 9444).String()), "(its address belongs to a server already linked here)"},
	} {
		status, raw := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", c_.body)
		if status != http.StatusConflict {
			t.Fatalf("%s: %d %s", name, status, raw)
		}
		// Each case is refused for its own reason (candidate review T7).
		if _, _, events := b.view.Pair.View(); len(events) == 0 || !strings.Contains(events[len(events)-1].Message, c_.reason) {
			t.Fatalf("%s: not refused %s: %+v", name, c_.reason, events)
		}
		if _, ok := b.peers()[d.id.Fingerprint]; ok {
			t.Fatalf("%s: the key was enrolled", name)
		}
		notBound(t, b, c.id.NodeID)
	}
	if !b.said("did not confirm its server ID and key itself") {
		t.Fatal("the refusal was not explained on the page")
	}
	refusals := 0
	for _, e := range logB.Since("", 0, 0).Entries {
		if e.Kind == audit.IntroductionRefused && e.Subject == d.id.Fingerprint {
			refusals++
		}
	}
	if refusals == 0 {
		t.Fatal("the refusal was not recorded")
	}
	// The real nas-c links with nas-b afterwards.
	pair(t, c, b)
	if pin, _ := NodeKey(b.dir, c.id.NodeID); pin != c.id.Fingerprint {
		t.Fatalf("nas-c's ID is tied to %q", pin)
	}
}

func TestIntroductionRefusedWhenTheNetworkAnnouncesThatIDUnderAnotherKey(t *testing.T) {
	l := newLAN()
	a, b, c, d := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start(), newLANNode(t, l, "nas-d", 8).start()
	pair(t, b, a)
	b.announce()
	c.announce()
	eventually(t, "nas-b to hear nas-c", func() bool {
		for _, f := range b.view.Discovery.List() {
			if f.NodeID == c.id.NodeID {
				return true
			}
		}
		return false
	})
	status, raw := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, c.id.NodeID, d, d.endpoint))
	if status != http.StatusConflict || !b.said("another server announces that server ID with a different key") {
		t.Fatalf("%d %s", status, raw)
	}
	notBound(t, b, c.id.NodeID)
}

func TestHonestIntroductionIsConfirmedAndTied(t *testing.T) {
	l := newLAN()
	a, b, d := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-d", 8).start()
	pair(t, b, a)
	status, raw := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, d.id.NodeID, d, d.endpoint))
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, raw)
	}
	if pin, _ := NodeKey(b.dir, d.id.NodeID); pin != d.id.Fingerprint || b.peers()[d.id.Fingerprint].IntroducedBy != a.id.Fingerprint {
		t.Fatalf("honest introduction not enrolled: %q %+v", pin, b.peers())
	}
	// A real server that is off cannot be confirmed: no link, nothing tied.
	e := newLANNode(t, l, "nas-e", 9)
	status, _ = rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, e.id.NodeID, e, e.endpoint))
	if status != http.StatusConflict {
		t.Fatal("an introduction was enrolled without the server's own answer:", status)
	}
	notBound(t, b, e.id.NodeID)
}

// A key already linked here is not checked again: introducing it changes
// nothing, even while that server does not answer (candidate review T7).
func TestIntroducingALinkedServerAgainChangesNothing(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, b, a)
	pair(t, c, b)
	kept := b.peers()[c.id.Fingerprint]
	status, raw := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, c.id.NodeID, c, ep4(41)))
	if status != http.StatusOK || !strings.Contains(string(raw), "already") {
		t.Fatalf("%d %s", status, raw)
	}
	if got := b.peers()[c.id.Fingerprint]; got.Endpoint != kept.Endpoint || got.NodeID != kept.NodeID {
		t.Fatalf("the linked server changed: %+v, was %+v", got, kept)
	}
}

func TestIntroductionCannotConfirmAClosedCandidate(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, b, a)
	c.lock(true)
	status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, c.id.NodeID, c, c.endpoint))
	if status != http.StatusConflict || !b.said("pairing is locked on the proposed server") {
		t.Fatal("missing closed-server refusal", status)
	}
	notBound(t, b, c.id.NodeID)
	if len(b.peers()) != 1 || len(c.peers()) != 0 {
		t.Fatal("closed introduction changed a registry")
	}
}
