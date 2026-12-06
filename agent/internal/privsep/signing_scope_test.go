package privsep

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A taken-over network process must not get a signature from the helper that
// another server's invitation reader accepts. The body below is a complete
// enrollment invitation from this server to another one, with a pairing
// marker added; the invitation reader ignores the marker.
func TestHelperRefusesInvitationWithPairingMarker(t *testing.T) {
	f := newFixture(t)
	recipientDir := filepath.Join(testutil.TempDir(t), "recipient")
	recipient, _, err := identity.LoadOrCreate(recipientDir)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	now := time.Now()
	crafted := map[string]any{
		"proto":     "mos-nodecontrol/pair/1",
		"type":      "request",
		"Protocol":  "mos-nodecontrol/enroll/1",
		"Peer":      federation.Peer{NodeID: f.id.NodeID, Fingerprint: f.id.Fingerprint, Endpoint: "10.0.0.7:9443"},
		"Public":    f.id.PublicKey,
		"Recipient": recipient.Fingerprint,
		"Issued":    now.Unix(),
		"Nonce":     nonce,
	}
	variants := map[string]map[string]any{"invitation keys": crafted}
	// The same with lower-case keys (the invitation reader ignores case) and
	// with the overlapping "peer" and "issued" keys a pairing message has.
	lower := map[string]any{}
	for k, v := range crafted {
		switch k {
		case "Protocol", "Public", "Recipient", "Nonce", "Peer", "Issued":
			lower[map[string]string{"Protocol": "protocol", "Public": "public", "Recipient": "recipient", "Nonce": "nonce", "Peer": "peer", "Issued": "issued"}[k]] = v
		default:
			lower[k] = v
		}
	}
	variants["lower-case keys"] = lower
	discover := map[string]any{}
	for k, v := range lower {
		discover[k] = v
	}
	discover["proto"], discover["type"] = "mos-nodecontrol/discover/1", "announce"
	variants["discovery marker"] = discover

	for name, v := range variants {
		body, _ := json.Marshal(v)
		code, sig := f.do("POST", "/sign/message", body)
		if code == http.StatusOK {
			packet, _ := json.Marshal(struct{ Body, Signature []byte }{body, sig})
			err := federation.Accept(recipientDir, f.id.Fingerprint, base64.RawURLEncoding.EncodeToString(packet), now)
			t.Errorf("%s: helper signed an invitation-shaped body; the invitation reader then said: %v", name, err)
		}
	}
}

// Keys that are not part of the protocol, repeated keys, keys in another case
// and trailing data are refused; ordinary messages still sign.
func TestHelperSignsOnlyExactMessageShapes(t *testing.T) {
	f := newFixture(t)
	refused := map[string]string{
		"unknown key":      `{"proto":"mos-nodecontrol/pair/1","type":"request","extra":1}`,
		"key of other one": `{"proto":"mos-nodecontrol/discover/1","type":"announce","commitment":"AA=="}`,
		"repeated key":     `{"proto":"mos-nodecontrol/pair/1","type":"request","proto":"mos-nodecontrol/pair/1"}`,
		"other case":       `{"Proto":"mos-nodecontrol/pair/1","type":"request"}`,
		"wrong value type": `{"proto":"mos-nodecontrol/pair/1","type":"request","issued":"soon"}`,
		"trailing data":    `{"proto":"mos-nodecontrol/pair/1","type":"request"} {}`,
		"array":            `[{"proto":"mos-nodecontrol/pair/1"}]`,
		"nested unknown":   `{"proto":"mos-nodecontrol/pair/1","type":"request","from":{"node_id":"x","Recipient":"y"}}`,
	}
	for name, body := range refused {
		if code, _ := f.do("POST", "/sign/message", []byte(body)); code == http.StatusOK {
			t.Errorf("signed %s: %s", name, body)
		}
	}
	for _, body := range []string{
		`{"proto":"mos-nodecontrol/pair/1","type":"request","from":{"node_id":"n","fingerprint":"f","endpoint":"10.0.0.2:9443"},"hostname":"a","public_key":"AA==","to":"t","commitment":"AA==","issued":1,"code_digits":10}`,
		`{"proto":"mos-nodecontrol/pair/1","type":"challenge","id":"i","to":"t","nonce_b":"AA==","hostname":"b","issued":1}`,
		`{"proto":"mos-nodecontrol/discover/1","type":"announce","node_id":"n","hostname":"h","endpoint":"10.0.0.2:9443","fingerprint":"f","public_key":"AA==","plugin_version":"1","issued":1,"nonce":"AA=="}`,
	} {
		if code, _ := f.do("POST", "/sign/message", []byte(body)); code != http.StatusOK {
			t.Errorf("refused an ordinary message (%d): %s", code, body)
		}
	}
}
