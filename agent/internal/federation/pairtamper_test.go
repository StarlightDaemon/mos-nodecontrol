package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/google/uuid"
)

// tamperApprover answers pairing calls on b's address with b's certificate, as
// a server whose answers have been changed on the way or by its own network
// process would. challenge and approval edit what it signs, challengeBy
// and approvalBy sign them, and without approve the request stays pending.
type tamperApprover struct {
	mu        sync.Mutex
	reveals   int
	nonceA    []byte
	challenge pairMessage
}

func serveTamperApprover(t *testing.T, l *fakeLAN, a, b, challengeBy, approvalBy *lanNode, challenge, approval func(*pairMessage), approve bool) *tamperApprover {
	t.Helper()
	keyOf := func(n *lanNode) ed25519.PrivateKey {
		_, key, err := identity.Signer(n.dir)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	challengeKey, approvalKey := keyOf(challengeBy), keyOf(approvalBy)
	f := &tamperApprover{}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/pair/request":
			nonce := make([]byte, 32)
			_, _ = rand.Read(nonce)
			m := pairMessage{Proto: pairProtocol, Type: "challenge", ID: uuid.NewString(), NonceB: nonce, To: a.id.Fingerprint,
				Hostname: b.name, Issued: time.Now().Unix(), CodeDigits: shortCode}
			f.challenge = m
			if challenge != nil {
				challenge(&m)
			}
			body, err := seal(challengeKey, m)
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		case strings.HasPrefix(r.URL.Path, "/v1/pair/reveal/"):
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				NonceA []byte `json:"nonce_a"`
			}
			_ = json.Unmarshal(raw, &body)
			f.reveals++
			f.nonceA = body.NonceA
			reply(w, map[string]string{"state": "pending"})
		case strings.HasPrefix(r.URL.Path, "/v1/pair/status/") && !approve:
			reply(w, map[string]string{"state": "pending"})
		case strings.HasPrefix(r.URL.Path, "/v1/pair/status/"):
			m := pairMessage{Proto: pairProtocol, Type: "approved", ID: f.challenge.ID,
				Peer: &Peer{NodeID: b.id.NodeID, Fingerprint: b.id.Fingerprint, Endpoint: b.endpoint}, PublicKey: b.id.PublicKey,
				Hostname: b.name, To: a.id.Fingerprint, NonceA: f.nonceA, NonceB: f.challenge.NonceB, Issued: time.Now().Unix()}
			if approval != nil {
				approval(&m)
			}
			packet, err := seal(approvalKey, m)
			if err != nil {
				t.Error(err)
			}
			reply(w, map[string]any{"state": "approved", "approved": json.RawMessage(packet)})
		default:
			reply(w, map[string]string{"state": "gone"})
		}
	})
	return f
}

// The requesting side checks the challenge before it reveals its own nonce.
// A challenge that is not for this request, or not from the server dialled,
// ends the request there: nothing waits, nothing is revealed, nothing is
// enrolled.
func TestRequesterRefusesATamperedChallenge(t *testing.T) {
	for name, tc := range map[string]struct {
		edit    func(m *pairMessage, a, c *lanNode)
		another bool // signed with another server's key
	}{
		// Accepted: the control case.
		"unchanged": {},
		// A challenge signed by a key that is not the certificate's would let
		// another server choose the nonce the code is made from.
		"signed by another key": {another: true},
		// A challenge of another protocol version is not read as this one.
		"another protocol": {edit: func(m *pairMessage, _, _ *lanNode) { m.Proto = "mos-nodecontrol/pair/2" }},
		// An approval or request played back as a challenge.
		"another type": {edit: func(m *pairMessage, _, _ *lanNode) { m.Type = "approved" }},
		// A challenge written for another requester.
		"addressed to another server": {edit: func(m *pairMessage, _, c *lanNode) { m.To = c.id.Fingerprint }},
		// A short nonce weakens the code both administrators compare.
		"short nonce": {edit: func(m *pairMessage, _, _ *lanNode) { m.NonceB = m.NonceB[:31] }},
		// The ID becomes part of a URL path; only a version 4 UUID is taken.
		"ID not a UUID": {edit: func(m *pairMessage, _, _ *lanNode) { m.ID = "../status/x" }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLAN()
			a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)
			signer := b
			if tc.another {
				signer = c
			}
			var edit func(*pairMessage)
			if tc.edit != nil {
				edit = func(m *pairMessage) { tc.edit(m, a, c) }
			}
			f := serveTamperApprover(t, l, a, b, signer, b, edit, nil, false)
			_, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, "")
			f.mu.Lock()
			reveals := f.reveals
			f.mu.Unlock()
			if name == "unchanged" {
				if err != nil || reveals != 1 || len(a.outgoing()) != 1 {
					t.Fatalf("a genuine challenge was refused: %v (reveals %d)", err, reveals)
				}
				return
			}
			if err == nil || reveals != 0 || len(a.outgoing()) != 0 || len(a.peers()) != 0 {
				t.Fatalf("taken: %v (reveals %d, waiting %d)", err, reveals, len(a.outgoing()))
			}
		})
	}
}

// The requesting side checks the approval against its own request before it
// enrolls the server that sent it. An approval that does not match is
// reported and enrolls nothing.
func TestRequesterRefusesATamperedApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		edit    func(m *pairMessage, b, c *lanNode)
		another bool
	}{
		// Accepted: the control case.
		"unchanged": {},
		// Only the key the connection was pinned to may approve.
		"signed by another key": {another: true},
		// Another protocol version is not read as this one.
		"another protocol": {edit: func(m *pairMessage, _, _ *lanNode) { m.Proto = "mos-nodecontrol/pair/2" }},
		// A challenge or request played back as an approval.
		"another type": {edit: func(m *pairMessage, _, _ *lanNode) { m.Type = "challenge" }},
		// An approval of another request.
		"another request ID": {edit: func(m *pairMessage, _, _ *lanNode) { m.ID = uuid.NewString() }},
		// An approval written for another requester.
		"addressed to another server": {edit: func(m *pairMessage, _, c *lanNode) { m.To = c.id.Fingerprint }},
		// An approval that names no server.
		"no server named": {edit: func(m *pairMessage, _, _ *lanNode) { m.Peer = nil }},
		// The key in the body must be the certificate's.
		"another public key": {edit: func(m *pairMessage, _, c *lanNode) { m.PublicKey = c.id.PublicKey }},
		// The nonces bind the approval to the code the administrator compared.
		"another requester nonce": {edit: func(m *pairMessage, _, _ *lanNode) { m.NonceA = make([]byte, 32) }},
		"another approver nonce":  {edit: func(m *pairMessage, _, _ *lanNode) { m.NonceB = make([]byte, 32) }},
		// The server is enrolled under the certificate's key and node ID only.
		"another fingerprint": {edit: func(m *pairMessage, _, c *lanNode) { m.Peer.Fingerprint = c.id.Fingerprint }},
		"another node ID":     {edit: func(m *pairMessage, _, c *lanNode) { m.Peer.NodeID = c.id.NodeID }},
		// Control traffic would go to an address off the LAN.
		"public address": {edit: func(m *pairMessage, _, _ *lanNode) { m.Peer.Endpoint = "203.0.113.9:9443" }},
		// Control traffic would go to another server on the LAN than the one dialled.
		"another LAN address": {edit: func(m *pairMessage, _, c *lanNode) { m.Peer.Endpoint = c.endpoint }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLAN()
			a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)
			signer := b
			if tc.another {
				signer = c
			}
			var edit func(*pairMessage)
			if tc.edit != nil {
				edit = func(m *pairMessage) { tc.edit(m, b, c) }
			}
			serveTamperApprover(t, l, a, b, b, signer, nil, edit, true)
			if _, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, ""); err != nil {
				t.Fatal(err)
			}
			if name == "unchanged" {
				eventually(t, "the genuine approval to enroll nas-b", func() bool {
					p, ok := a.peers()[b.id.Fingerprint]
					return ok && p.NodeID == b.id.NodeID && p.Endpoint == b.endpoint && a.said("Paired with nas-b")
				})
				return
			}
			eventually(t, "the approval to be refused", func() bool { return a.said("did not match") && len(a.outgoing()) == 0 })
			if len(a.peers()) != 0 || a.said("Paired with") {
				t.Fatalf("a tampered approval enrolled %v", a.peers())
			}
		})
	}
}

// The approving side reads a request only as what its certificate says the
// sender is. Each refusal leaves nothing waiting for the administrator.
func TestApproverRefusesARequestThatDoesNotMatchItsSender(t *testing.T) {
	for name, tc := range map[string]struct {
		from, sender func(a, b, c *lanNode) *lanNode
		edit         func(m *pairMessage, c *lanNode)
	}{
		// Accepted: the control case.
		"unchanged": {},
		// A challenge or approval played back as a request.
		"another type": {edit: func(m *pairMessage, _ *lanNode) { m.Type = "challenge" }},
		// The key in the body must be the certificate's.
		"another public key": {edit: func(m *pairMessage, c *lanNode) { m.PublicKey = c.id.PublicKey }},
		// The server would be enrolled under a key it does not hold.
		"another fingerprint": {edit: func(m *pairMessage, c *lanNode) { m.From.Fingerprint = c.id.Fingerprint }},
		// A server never pairs with itself.
		"from itself": {
			from:   func(_, b, _ *lanNode) *lanNode { return b },
			sender: func(_, b, _ *lanNode) *lanNode { return b },
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLAN()
			a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7)
			from, sender := a, a
			if tc.from != nil {
				from, sender = tc.from(a, b, c), tc.sender(a, b, c)
			}
			var edit func(*pairMessage)
			if tc.edit != nil {
				edit = func(m *pairMessage) { tc.edit(m, c) }
			}
			status, code, _ := rawRequest(t, from, sender, b, edit)
			if name == "unchanged" {
				if status != http.StatusOK || len(b.inbound()) != 1 {
					t.Fatalf("a genuine request: %d %q", status, code)
				}
				return
			}
			if status == http.StatusOK || code != "rejected" || len(b.inbound()) != 0 || len(b.peers()) != 0 {
				t.Fatalf("taken: %d %q, %d stored", status, code, len(b.inbound()))
			}
		})
	}
}
