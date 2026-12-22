package federation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

var bg = context.Background()

// enrollPeer seeds test data outside the direct approval protocol.
func enrollPeer(dir string, peer Peer) error {
	return edit(dir, func(r registry) error { return r.add(peer) })
}

func (n *lanNode) request(to *lanNode) OutgoingView {
	n.t.Helper()
	view, err := n.view.Pair.Request(bg, to.id.Fingerprint, to.endpoint, "")
	if err != nil {
		n.t.Fatal(err)
	}
	return view
}

// inbound lists the IDs of every stored request, including ones whose code is not fixed yet.
func (n *lanNode) inbound() []string {
	p := n.view.Pair
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for _, r := range p.in {
		ids = append(ids, r.ID)
	}
	return ids
}
func (n *lanNode) resetRate() {
	p := n.view.Pair
	p.mu.Lock()
	p.rate = map[netip.Addr][]time.Time{}
	p.mu.Unlock()
}
func (n *lanNode) waiting() []RequestView { in, _, _ := n.view.Pair.View(); return in }
func (n *lanNode) outgoing() []OutgoingView {
	_, out, _ := n.view.Pair.View()
	return out
}
func (n *lanNode) said(part string) bool {
	_, _, events := n.view.Pair.View()
	for _, e := range events {
		if strings.Contains(e.Message, part) {
			return true
		}
	}
	return false
}

func linked(a, b *lanNode) bool {
	_, ab := a.peers()[b.id.Fingerprint]
	_, ba := b.peers()[a.id.Fingerprint]
	return ab && ba
}

// pair runs one complete pairing: one request on a, one approval on b.
func pair(t *testing.T, a, b *lanNode) {
	t.Helper()
	out := a.request(b)
	in := b.waiting()
	if len(in) != 1 || in[0].Code != out.Code || in[0].Hostname != a.name || in[0].State != "pending" {
		t.Fatalf("request not listed with the same code: %+v vs %+v", in, out)
	}
	if err := b.view.Pair.Approve(in[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, a.name+" and "+b.name+" to enroll each other", func() bool { return linked(a, b) })
	eventually(t, "both sides to report the pairing", func() bool {
		return a.said("Paired with "+b.name) && b.said("Paired with "+a.name) && len(b.waiting()) == 0 && len(a.outgoing()) == 0
	})
}

func TestPairWithCodeAndOneApproval(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	out := a.request(b)
	if len(out.Code) != 7 || out.Code[3] != ' ' || out.State != "waiting" || out.Hostname != "nas-b" || out.SecondsLeft < 590 {
		t.Fatalf("outgoing = %+v", out)
	}
	select {
	case note := <-b.notes:
		if note != PairNoticeMessage || strings.Contains(note, out.Code) || strings.Contains(note, "nas-a") {
			t.Fatal("unexpected pairing notification content")
		}
	case <-time.After(time.Second):
		t.Fatal("no notification")
	}
	// Nothing is enrolled before the approval.
	if len(a.peers())+len(b.peers()) != 0 {
		t.Fatal("enrolled before approval")
	}
	in := b.waiting()
	if len(in) != 1 || in[0].Code != out.Code || in[0].Endpoint != a.endpoint || in[0].Fingerprint != a.id.Fingerprint {
		t.Fatalf("waiting = %+v", in)
	}
	// Both agents restart while the request waits: no page and no memory is needed.
	a.restart()
	b.restart()
	if got := b.waiting(); len(got) != 1 || got[0].Code != out.Code {
		t.Fatalf("request lost in restart: %+v", got)
	}
	if got := a.outgoing(); len(got) != 1 || got[0].Code != out.Code {
		t.Fatalf("outgoing request lost in restart: %+v", got)
	}
	if err := b.view.Pair.Approve(in[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both registries to hold each other", func() bool { return linked(a, b) })
	pa, pb := a.peers()[b.id.Fingerprint], b.peers()[a.id.Fingerprint]
	if pa.NodeID != b.id.NodeID || pa.Endpoint != b.endpoint || pb.NodeID != a.id.NodeID || pb.Endpoint != a.endpoint || pa.Added == 0 || pb.Added == 0 || pa.IntroducedBy != "" {
		t.Fatalf("registries: %+v %+v", pa, pb)
	}
	eventually(t, "the approver to see the requester finish", func() bool { return len(b.waiting()) == 0 && b.said("Paired with nas-a") })
	if b.view.Pair.Approve(in[0].ID) == nil {
		t.Fatal("approved twice")
	}
	// Enrolled traffic works in both directions.
	for _, n := range []*lanNode{a, b} {
		rows, err := n.view.Observe(bg)
		if err != nil || len(rows) != 1 || !rows[0].Reachable {
			t.Fatalf("%s cannot read its peer: %+v %v", n.name, rows, err)
		}
	}
	// A second pairing of the same two is refused with a next step.
	if _, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, ""); err == nil || !strings.Contains(err.Error(), "already paired") {
		t.Fatal("paired twice:", err)
	}
	raw, _ := os.ReadFile(filepath.Join(a.dir, "pairing.json"))
	if st, err := os.Stat(filepath.Join(a.dir, "pairing.json")); err != nil || st.Mode().Perm() != 0600 || strings.Contains(string(raw), "nonce_a\":\"") {
		t.Fatalf("finished request left on disk: %s", raw)
	}
}

func TestPairByAddress(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	for _, bad := range []string{"", "nas-b", "203.0.113.9", "nas-b.example:9443", a.ip.String()} {
		if _, err := a.view.Pair.Request(bg, "", "", bad); err == nil {
			t.Fatalf("paired by %q", bad)
		}
	}
	if _, err := a.view.Pair.Request(bg, "", "", ip4(99).String()); err == nil || !strings.Contains(err.Error(), "Couldn't reach "+ip4(99).String()+" on port 9443") {
		t.Fatal("unreachable server:", err)
	}
	out, err := a.view.Pair.Request(bg, "", "", b.ip.String())
	if err != nil || out.Hostname != "nas-b" || out.Fingerprint != b.id.Fingerprint {
		t.Fatalf("pair by address: %+v %v", out, err)
	}
	in := b.waiting()
	if len(in) != 1 || in[0].Code != out.Code {
		t.Fatalf("codes differ: %+v", in)
	}
	if err := b.view.Pair.Approve(in[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "pairing by address", func() bool { return linked(a, b) })
}

func TestKeySubstitutionShowsDifferentCodes(t *testing.T) {
	l := newLAN()
	a, m, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-a", 9).start(), newLANNode(t, l, "nas-b", 6).start()
	// nas-a was tricked into dialling the attacker, who relays a request of
	// its own to nas-b under nas-a's name.
	toAttacker := a.request(m)
	fromAttacker := m.request(b)
	in := b.waiting()
	if len(in) != 1 || in[0].Hostname != "nas-a" {
		t.Fatalf("waiting = %+v", in)
	}
	if in[0].Code == toAttacker.Code || in[0].Code != fromAttacker.Code {
		t.Fatalf("an attacker in the middle produced the code the administrator expects: %s", in[0].Code)
	}
	// The code binds both keys and both nonces.
	na, nb := []byte("a-nonce"), []byte("b-nonce")
	base := PairCode(a.id.Fingerprint, b.id.Fingerprint, na, nb)
	for _, other := range []string{
		PairCode(m.id.Fingerprint, b.id.Fingerprint, na, nb), PairCode(a.id.Fingerprint, m.id.Fingerprint, na, nb),
		PairCode(b.id.Fingerprint, a.id.Fingerprint, na, nb), PairCode(a.id.Fingerprint, b.id.Fingerprint, nb, nb),
	} {
		if other == base {
			t.Fatal("code ignores an input")
		}
	}
}

// rawRequest posts a pairing request built by edit, signed by from and sent
// with sender's certificate.
func rawRequest(t *testing.T, from, sender, to *lanNode, edit func(*pairMessage)) (int, string, []byte) {
	t.Helper()
	id, key, err := identity.Signer(from.dir)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	m := pairMessage{Proto: pairProtocol, Type: "request", From: &Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: from.endpoint},
		Hostname: from.name, PublicKey: id.PublicKey, To: to.id.Fingerprint, Commitment: commitment(nonce), Issued: time.Now().Unix()}
	if edit != nil {
		edit(&m)
	}
	body, err := seal(key, m)
	if err != nil {
		t.Fatal(err)
	}
	status, raw := rawCall(t, sender, to, http.MethodPost, "/v1/pair/request", body)
	var refusal struct{ Error string }
	_ = json.Unmarshal(raw, &refusal)
	return status, refusal.Error, body
}

func TestPairRequestChecks(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	for name, tc := range map[string]struct {
		sender *lanNode
		edit   func(*pairMessage)
		want   string
	}{
		"addressed to another server": {a, func(m *pairMessage) { m.To = c.id.Fingerprint }, "rejected"},
		"signed by another key":       {c, nil, "rejected"},
		"endpoint is not the source":  {a, func(m *pairMessage) { m.From.Endpoint = c.endpoint }, "rejected"},
		"public endpoint":             {a, func(m *pairMessage) { m.From.Endpoint = "203.0.113.9:9443" }, "rejected"},
		"another node ID":             {a, func(m *pairMessage) { m.From.NodeID = c.id.NodeID }, "rejected"},
		"wrong protocol":              {a, func(m *pairMessage) { m.Proto = "mos-nodecontrol/pair/2" }, "rejected"},
		"short commitment":            {a, func(m *pairMessage) { m.Commitment = m.Commitment[:16] }, "rejected"},
		"unprintable host name":       {a, func(m *pairMessage) { m.Hostname = "nas\x00a" }, "rejected"},
		"clock differs":               {a, func(m *pairMessage) { m.Issued -= 660 }, "clock"},
	} {
		b.resetRate() // the per-address limit has its own test
		status, code, _ := rawRequest(t, a, tc.sender, b, tc.edit)
		if status == http.StatusOK || code != tc.want {
			t.Errorf("%s: status %d, error %q", name, status, code)
		}
	}
	if len(b.waiting()) != 0 || len(b.inbound()) != 0 {
		t.Fatal("a rejected request is waiting")
	}
	// A valid request, then the identical bytes again: a replay.
	b.resetRate()
	status, _, body := rawRequest(t, a, a, b, nil)
	if status != http.StatusOK {
		t.Fatal("valid request refused", status)
	}
	if status, raw := rawCall(t, a, b, http.MethodPost, "/v1/pair/request", body); status != http.StatusBadRequest || !strings.Contains(string(raw), "rejected") {
		t.Fatal("replayed request accepted", status)
	}
	// Replayed after the request expired: still refused, by the commitment
	// record and then by the clock check.
	for _, later := range []time.Duration{pairLifetime + time.Second, pairLifetime + 2*clockWindow + time.Second} {
		b.offset.Store(int64(later))
		b.resetRate()
		if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/pair/request", body); status == http.StatusOK {
			t.Fatalf("request replayed %v later was accepted", later)
		}
	}
	b.offset.Store(0)
	// A request whose nonce does not match its commitment never reaches the administrator.
	b.resetRate()
	status, _, _ = rawRequest(t, a, a, b, nil)
	if status != http.StatusOK || len(b.inbound()) != 1 {
		t.Fatal("request refused", status)
	}
	id := b.inbound()[0]
	if status, _ := rawCall(t, c, b, http.MethodPost, "/v1/pair/reveal/"+id, mustJSON(t, map[string][]byte{"nonce_a": make([]byte, 32)})); status == http.StatusOK {
		t.Fatal("another server revealed the nonce")
	}
	if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/pair/reveal/"+id, mustJSON(t, map[string][]byte{"nonce_a": make([]byte, 32)})); status == http.StatusOK || len(b.inbound()) != 0 {
		t.Fatal("wrong nonce accepted")
	}
	// Status and cancel answer only the requester.
	out := a.request(b)
	if status, raw := rawCall(t, c, b, http.MethodGet, "/v1/pair/status/"+out.ID, nil); status != http.StatusOK || !strings.Contains(string(raw), `"gone"`) {
		t.Fatalf("status leaked to another server: %s", raw)
	}
	rawCall(t, c, b, http.MethodPost, "/v1/pair/cancel/"+out.ID, nil)
	if len(b.waiting()) != 1 {
		t.Fatal("another server cancelled the request")
	}
	// An oversized body is refused.
	b.resetRate()
	if status, _ := rawCall(t, c, b, http.MethodPost, "/v1/pair/request", make([]byte, maxPairBody+1)); status != http.StatusBadRequest {
		t.Fatal("oversized request:", status)
	}
}

func TestPairLimits(t *testing.T) {
	l := newLAN()
	b := newLANNode(t, l, "nas-b", 6).start()
	// One address may ask five times a minute.
	a := newLANNode(t, l, "nas-a", 5).start()
	for i := range requestsPerIP + 1 {
		status, code, _ := rawRequest(t, a, a, b, nil)
		if want := i < requestsPerIP; want != (status == http.StatusOK) || (!want && (status != http.StatusTooManyRequests || code != "busy")) {
			t.Fatalf("request %d: status %d %q", i+1, status, code)
		}
	}
	// A newer request from the same key replaced the older ones.
	if got := len(b.inbound()); got != 1 {
		t.Fatalf("%d requests from one key", got)
	}
	b.offset.Store(int64(61 * time.Second))
	if status, _, _ := rawRequest(t, a, a, b, nil); status != http.StatusOK {
		t.Fatal("limit did not reset after a minute")
	}
	// At most eight requests wait in total.
	var asked []*lanNode
	for i := range maxInbound {
		n := newLANNode(t, l, "nas-x", byte(20+i)).start()
		if i == maxInbound-1 {
			if _, err := n.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, ""); err == nil || !strings.Contains(err.Error(), "too many pairing requests") {
				t.Fatal("ninth request:", err)
			}
			break
		}
		n.request(b)
		asked = append(asked, n)
	}
	if got := len(b.inbound()); got != maxInbound {
		t.Fatalf("%d requests waiting", got)
	}
	// Declining one makes room.
	if err := b.view.Pair.Decline(b.waiting()[0].ID); err != nil {
		t.Fatal(err)
	}
	late := newLANNode(t, l, "nas-y", 40).start()
	late.request(b)
	_ = asked
}

func TestDeclineCancelAndExpiry(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	// Decline on the receiving server.
	a.request(b)
	if err := b.view.Pair.Decline(b.waiting()[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the requester to hear the decline", func() bool { return len(a.outgoing()) == 0 && a.said("nas-b declined the pairing request") })
	if !b.said("You declined the pairing request from nas-a") || len(b.waiting()) != 0 {
		t.Fatal("decline not reported on the receiver")
	}
	// Cancel on the requesting server.
	out := a.request(b)
	if err := a.view.Pair.Cancel(bg, out.ID); err != nil {
		t.Fatal(err)
	}
	if len(b.waiting()) != 0 || !b.said("nas-a cancelled its pairing request") || !a.said("You cancelled the pairing request to nas-b") || len(a.outgoing()) != 0 {
		t.Fatal("cancel not applied on both sides")
	}
	if b.view.Pair.Approve(out.ID) == nil {
		t.Fatal("approved a cancelled request")
	}
	// Expiry on both sides.
	out = a.request(b)
	a.offset.Store(int64(pairLifetime + time.Second))
	b.offset.Store(int64(pairLifetime + time.Second))
	eventually(t, "the requester to see the expiry", func() bool { return len(a.outgoing()) == 0 && a.said("The pairing request to nas-b expired") })
	if len(b.waiting()) != 0 || !b.said("The pairing request from nas-a expired") || b.view.Pair.Approve(out.ID) == nil {
		t.Fatal("expired request still waiting on the receiver")
	}
	if len(a.peers())+len(b.peers()) != 0 {
		t.Fatal("something was enrolled")
	}
	// An approval the requester never collects is shown as one-sided.
	a.offset.Store(0)
	b.offset.Store(0)
	out = a.request(b)
	a.stop()
	if err := b.view.Pair.Approve(out.ID); err != nil {
		t.Fatal(err)
	}
	if got := b.waiting(); len(got) != 1 || got[0].State != "approved" {
		t.Fatalf("waiting = %+v", got)
	}
	b.offset.Store(int64(pairLifetime + time.Second))
	if got := b.waiting(); len(got) != 1 || got[0].State != "one-sided" {
		t.Fatalf("waiting = %+v", got)
	}
	if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if got := b.waiting(); len(got) != 0 {
		t.Fatalf("removed link still listed: %+v", got)
	}
}

func TestClusterIntroductions(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, b, a)
	pair(t, c, a)
	eventually(t, "nas-b and nas-c to be introduced", func() bool { return linked(b, c) })
	bc, cb := b.peers()[c.id.Fingerprint], c.peers()[b.id.Fingerprint]
	if bc.IntroducedBy != a.id.Fingerprint || cb.IntroducedBy != a.id.Fingerprint || bc.Endpoint != c.endpoint || cb.NodeID != b.id.NodeID || bc.Added == 0 {
		t.Fatalf("introduced entries: %+v %+v", bc, cb)
	}
	eventually(t, "the introduced servers to say how they were linked", func() bool {
		return b.said("Linked with nas-c automatically. It was added via nas-a") && c.said("Linked with nas-b automatically. It was added via nas-a")
	})
	for _, n := range []*lanNode{a, b, c} {
		rows, err := n.view.Observe(bg)
		if err != nil || len(rows) != 2 || !rows[0].Reachable || !rows[1].Reachable {
			t.Fatalf("%s does not reach both peers: %+v %v", n.name, rows, err)
		}
	}
	// Removing a link is local; it does not spread.
	if err := Revoke(b.dir, c.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if !linked(a, c) || !linked(a, b) {
		t.Fatal("removal spread through the cluster")
	}
}

func TestIntroductionsCanBeTurnedOff(t *testing.T) {
	for _, refuser := range []string{"member", "newcomer"} {
		l := newLAN()
		a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
		off, on := b, c
		if refuser == "newcomer" {
			off, on = c, b
		}
		off.view.Pair.AcceptIntroductions = false
		// Keep a second direct request pending. Otherwise the newcomer
		// closes discovery on success, before a member can verify its identity.
		waiting := off.request(newLANNode(t, l, "nas-d", 8).start())
		pair(t, a, b)
		pair(t, a, c)
		eventually(t, "both pages to say they are not linked ("+refuser+" refuses)", func() bool {
			return off.said("Automatic links are turned off here") && on.said(off.name+" is in this cluster but did not accept an automatic link") &&
				a.said(off.name+" did not accept an automatic link")
		})
		if _, ok := b.peers()[c.id.Fingerprint]; ok {
			t.Fatal(refuser, "refuses: nas-b enrolled nas-c")
		}
		if _, ok := c.peers()[b.id.Fingerprint]; ok {
			t.Fatal(refuser, "refuses: nas-c enrolled nas-b")
		}
		if !linked(a, b) || !linked(a, c) {
			t.Fatal("direct pairings were lost")
		}
		// They can still be paired directly.
		if err := off.view.Pair.Cancel(bg, waiting.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the completed direct link to close pairing", off.view.Pair.Locked)
		off.lock(false)
		pair(t, c, b)
		for _, n := range []*lanNode{a, b, c} {
			n.stop()
		}
	}
}

func TestIntroductionRetriesUntilTheMemberReturns(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	a.view.Pair.Retries = 200
	pair(t, b, a)
	b.stop()
	pair(t, c, a)
	time.Sleep(60 * time.Millisecond)
	if _, ok := c.peers()[b.id.Fingerprint]; ok {
		t.Fatal("half a link was made while nas-b was off")
	}
	b.build()
	b.start()
	eventually(t, "the link once nas-b is back", func() bool { return linked(b, c) })
}

func TestIntroductionChecks(t *testing.T) {
	l := newLAN()
	a, b, c, d := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start(), newLANNode(t, l, "nas-d", 8).start()
	pair(t, b, a)
	intro := func(about *lanNode, edit func(*introduction)) []byte {
		in := introduction{Peer: Peer{NodeID: about.id.NodeID, Fingerprint: about.id.Fingerprint, Endpoint: about.endpoint}, PublicKey: about.id.PublicKey, Hostname: about.name}
		if edit != nil {
			edit(&in)
		}
		return mustJSON(t, in)
	}
	// A caller that is not enrolled cannot introduce anyone.
	if status, _ := rawCall(t, c, b, http.MethodPost, "/v1/peers/introduce", intro(d, nil)); status != http.StatusForbidden {
		t.Fatal("unenrolled introduction:", status)
	}
	for name, body := range map[string][]byte{
		"key does not match fingerprint": intro(d, func(in *introduction) { in.PublicKey = c.id.PublicKey }),
		"public endpoint":                intro(d, func(in *introduction) { in.Peer.Endpoint = "203.0.113.9:9443" }),
		"another subnet": intro(d, func(in *introduction) {
			in.Peer.Endpoint = netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 1, 8}), PeerPort).String()
		}),
		"the receiver itself": intro(b, nil),
		"the caller itself":   intro(a, nil),
		"bad node ID":         intro(d, func(in *introduction) { in.Peer.NodeID = "x" }),
		"not JSON":            []byte("{"),
	} {
		if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", body); status == http.StatusOK {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(b.peers()) != 1 {
		t.Fatalf("a rejected introduction was enrolled: %v", b.peers())
	}
	// An already enrolled key is left exactly as it was.
	pair(t, c, b) // nas-a introduces nothing new to nas-b here: nas-b has no other peers but nas-a
	before := b.peers()[c.id.Fingerprint]
	status, raw := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(c, func(in *introduction) { in.Peer.Endpoint = ep4(70) }))
	if after := b.peers()[c.id.Fingerprint]; status != http.StatusOK || !strings.Contains(string(raw), "already") || after != before || after.IntroducedBy != "" {
		t.Fatalf("introduction changed an enrolled peer: %d %s %+v", status, raw, after)
	}
	// The same key under another node ID, or the same node ID under another key, is refused.
	if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(c, func(in *introduction) { in.Peer.NodeID = d.id.NodeID })); status != http.StatusConflict {
		t.Fatal("enrolled key under a new node ID:", status)
	}
	if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(d, func(in *introduction) { in.Peer.NodeID = c.id.NodeID })); status != http.StatusConflict {
		t.Fatal("enrolled node ID under a new key:", status)
	}
	// "Declined" only takes back a link the same caller introduced.
	status, _ = rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(c, func(in *introduction) { in.Declined = true }))
	if _, kept := b.peers()[c.id.Fingerprint]; status != http.StatusOK || !kept {
		t.Fatal("a member removed a link it did not introduce")
	}
	if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(d, nil)); status != http.StatusOK || b.peers()[d.id.Fingerprint].IntroducedBy != a.id.Fingerprint {
		t.Fatal("valid introduction refused:", status)
	}
	rawCall(t, c, b, http.MethodPost, "/v1/peers/introduce", intro(d, func(in *introduction) { in.Declined = true }))
	if _, kept := b.peers()[d.id.Fingerprint]; !kept {
		t.Fatal("another member took back the introduction")
	}
	rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", intro(d, func(in *introduction) { in.Declined = true }))
	if _, kept := b.peers()[d.id.Fingerprint]; kept {
		t.Fatal("the introducer could not take back its introduction")
	}
}

func TestUnenrolledCertificateIsRefusedOutsidePairing(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	called := false
	b.stop()
	b.build()
	b.view.Control = func(string, http.ResponseWriter, *http.Request) { called = true }
	b.start()
	pair(t, a, b)
	for _, route := range [][2]string{
		{http.MethodGet, "/v1/node"}, {http.MethodPost, "/v1/control/command"}, {http.MethodPost, "/v1/control/disconnect"},
		{http.MethodPost, "/v1/control/anything/else"}, {http.MethodPost, "/v1/peers/introduce"}, {http.MethodGet, "/"},
		{http.MethodGet, "/v1/unknown"}, {http.MethodGet, "/v1/pair"}, {http.MethodDelete, "/v1/pair/hello"}, {http.MethodGet, "/v1/pair/../node"},
	} {
		if status, _ := rawCall(t, c, b, route[0], route[1], nil); status != http.StatusForbidden {
			t.Errorf("%s %s: status %d for a certificate that is not enrolled", route[0], route[1], status)
		}
	}
	if called {
		t.Fatal("control handler reached without enrollment")
	}
	if status, _ := rawCall(t, c, b, http.MethodGet, "/v1/pair/hello", nil); status != http.StatusOK {
		t.Fatal("pairing route refused:", status)
	}
	// The enrolled peer is served, until it is removed.
	if status, _ := rawCall(t, a, b, http.MethodGet, "/v1/node", nil); status != http.StatusOK {
		t.Fatal("enrolled peer refused:", status)
	}
	if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/control/command", nil); status != http.StatusOK || !called {
		t.Fatal("enrolled peer could not reach control:", status)
	}
	if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if status, _ := rawCall(t, a, b, http.MethodGet, "/v1/node", nil); status != http.StatusForbidden {
		t.Fatal("removed peer still served:", status)
	}
}

func TestRegistryVersionOneIsReadAndUpgraded(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)
	old := map[string]any{"version": 1, "consumed": map[string]int64{},
		"peers": map[string]any{b.id.Fingerprint: map[string]string{"node_id": b.id.NodeID, "fingerprint": b.id.Fingerprint, "endpoint": b.endpoint}}}
	path := filepath.Join(a.dir, "peers.json")
	if err := os.WriteFile(path, mustJSON(t, old), 0600); err != nil {
		t.Fatal(err)
	}
	if got := a.peers(); len(got) != 1 || got[b.id.Fingerprint].NodeID != b.id.NodeID || got[b.id.Fingerprint].Added != 0 {
		t.Fatalf("version 1 registry not read: %+v", got)
	}
	if err := enrollPeer(a.dir, Peer{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: b.id.Fingerprint, Added: 7}); err != nil {
		t.Fatal(err)
	}
	var saved registry
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Version != registryVersion || len(saved.Peers) != 2 || saved.Peers[c.id.Fingerprint].IntroducedBy != b.id.Fingerprint {
		t.Fatalf("not upgraded: %s", raw)
	}
	if err := os.WriteFile(path, []byte(`{"version":3,"peers":{},"consumed":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Peers(a.dir); err == nil {
		t.Fatal("unknown registry version accepted")
	}
}

func TestConsoleEnrollmentStillWorks(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	now := time.Now()
	for _, pairOf := range [][2]*lanNode{{a, b}, {b, a}} {
		from, to := pairOf[0], pairOf[1]
		inv, err := Invite(from.dir, from.endpoint, to.id.Fingerprint, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := Accept(to.dir, from.id.Fingerprint, inv, now); err != nil {
			t.Fatal(err)
		}
		// The graphical retry of an invitation that was already applied still succeeds.
		again, _ := Invite(from.dir, from.endpoint, to.id.Fingerprint, now)
		if err := AcceptMatching(to.dir, from.id.Fingerprint, again, now); err != nil {
			t.Fatal("matching retry refused:", err)
		}
	}
	if !linked(a, b) || a.peers()[b.id.Fingerprint].Added != now.Unix() {
		t.Fatalf("console enrollment: %+v", a.peers())
	}
	rows, err := a.view.Observe(bg)
	if err != nil || len(rows) != 1 || !rows[0].Reachable {
		t.Fatalf("console-enrolled peer unreachable: %+v %v", rows, err)
	}
}
