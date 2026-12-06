package federation

import (
	"encoding/json"
	"testing"
)

// Every message this build seals through the helper must still be signable,
// byte for byte as json.Marshal writes it (that is what peers, 0.9.14
// included, verify).
func TestSignableMessageAcceptsEverySealedShape(t *testing.T) {
	key := make([]byte, 32)
	nonce := make([]byte, 32)
	peer := &Peer{NodeID: "n", Fingerprint: "f", Endpoint: "10.0.0.2:9443"}
	for name, v := range map[string]any{
		"announce":           announcement{discoverProtocol, "announce", "n", "host", "10.0.0.2:9443", "f", key, "0.9.15", 1, nonce[:16]},
		"request":            pairMessage{Proto: pairProtocol, Type: "request", From: peer, Hostname: "h", PublicKey: key, To: "t", Commitment: nonce, Issued: 1, CodeDigits: 6},
		"request long":       pairMessage{Proto: pairProtocol, Type: "request", From: peer, Hostname: "h", PublicKey: key, To: "t", Commitment: nonce, Issued: 1, CodeDigits: 10},
		"challenge":          pairMessage{Proto: pairProtocol, Type: "challenge", ID: "i", NonceB: nonce, To: "t", Hostname: "h", Issued: 1, CodeDigits: 6},
		"approved":           pairMessage{Proto: pairProtocol, Type: "approved", ID: "i", Peer: peer, PublicKey: key, Hostname: "h", To: "t", NonceA: nonce, NonceB: nonce, Issued: 1},
		"introduced peer":    pairMessage{Proto: pairProtocol, Type: "approved", ID: "i", Peer: &Peer{NodeID: "n", Fingerprint: "f", Endpoint: "e", IntroducedBy: "x", Added: 2}, To: "t", Issued: 1},
		"challenge no digit": pairMessage{Proto: pairProtocol, Type: "challenge", ID: "i", NonceB: nonce, To: "t", Issued: 1},
	} {
		body, _ := json.Marshal(v)
		if !SignableMessage(body) {
			t.Errorf("%s: not signable: %s", name, body)
		}
		if invitationProtocol(body) == protocol {
			t.Errorf("%s: reads as an invitation", name)
		}
	}
}

func invitationProtocol(body []byte) string {
	var inv invitation
	if json.Unmarshal(body, &inv) != nil {
		return ""
	}
	return inv.Protocol
}

// No body the helper agrees to sign reads as an enrollment invitation: the
// invitation reader would find its protocol field empty and refuse it.
func FuzzSignableIsNeverInvitation(f *testing.F) {
	for _, seed := range []string{
		`{"proto":"mos-nodecontrol/pair/1","type":"request"}`,
		`{"proto":"mos-nodecontrol/pair/1","type":"request","Protocol":"mos-nodecontrol/enroll/1","Public":"AA==","Recipient":"r"}`,
		`{"proto":"mos-nodecontrol/pair/1","protocol":"mos-nodecontrol/enroll/1"}`,
		`{"proto":"mos-nodecontrol/discover/1","type":"announce","PROTOCOL":"mos-nodecontrol/enroll/1"}`,
		`{"proto":"mos-nodecontrol/pair/1","peer":{"node_id":"n"},"issued":1}`,
		`{"proto":"mos-nodecontrol/pair/1","Protocol":"mos-nodecontrol/enroll/1"}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if SignableMessage(body) && invitationProtocol(body) != "" {
			t.Fatalf("signable body has an invitation protocol: %q", body)
		}
	})
}
