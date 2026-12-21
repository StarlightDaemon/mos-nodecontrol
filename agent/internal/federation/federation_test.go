package federation

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

type testNode struct {
	dir, endpoint, sock string
	id                  *identity.Identity
	view                *Overview
}

func newNode(t *testing.T, idx byte) *testNode {
	t.Helper()
	n := &testNode{dir: filepath.Join(testutil.TempDir(t), "s"), sock: filepath.Join(testutil.TempDir(t), "p")}
	addr := netip.AddrFrom16([16]byte{0: 0xfd, 15: idx})
	n.endpoint = netip.AddrPortFrom(addr, 4444).String()
	var err error
	n.id, _, err = identity.LoadOrCreate(n.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetPairingLock(n.dir, false); err != nil {
		t.Fatal(err)
	}
	n.view = NewOverview(n.dir, func() health.Report {
		return health.Report{NodeID: &n.id.NodeID, PluginVersion: "test", Status: "ok", Warnings: []string{"local-only detail"}}
	})
	return n
}

func enroll(t *testing.T, from, to *testNode, now time.Time) string {
	t.Helper()
	inv, err := Invite(from.dir, from.endpoint, to.id.Fingerprint, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := Accept(to.dir, from.id.Fingerprint, inv, now); err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestInviteValidationAndReplay(t *testing.T) {
	a, b, c := newNode(t, 1), newNode(t, 2), newNode(t, 3)
	now := time.Now().Truncate(time.Second)
	inv, err := Invite(a.dir, a.endpoint, b.id.Fingerprint, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir, pin string
		at       time.Time
	}{
		{b.dir, a.id.Fingerprint, now.Add(inviteLifetime)},
		{c.dir, a.id.Fingerprint, now},
		{b.dir, c.id.Fingerprint, now},
		{b.dir, a.id.Fingerprint, now.Add(-time.Second)},
	} {
		if Accept(tc.dir, tc.pin, inv, tc.at) == nil {
			t.Fatal("invalid invite accepted")
		}
	}
	raw, _ := base64.RawURLEncoding.DecodeString(inv)
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	e.Signature[0] ^= 1
	raw, _ = json.Marshal(e)
	if Accept(b.dir, a.id.Fingerprint, base64.RawURLEncoding.EncodeToString(raw), now) == nil {
		t.Fatal("bad signature accepted")
	}
	if err := Accept(b.dir, a.id.Fingerprint, inv, now); err != nil {
		t.Fatal(err)
	}
	if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if Accept(b.dir, a.id.Fingerprint, inv, now) == nil {
		t.Fatal("consumed invitation accepted after revocation")
	}
	if err := os.WriteFile(filepath.Join(b.dir, "peers.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Peers(b.dir); err == nil {
		t.Fatal("invalid store accepted")
	}
}

func TestLANEndpoint(t *testing.T) {
	for _, addr := range []string{"", ":443", "0.0.0.0:443", "[::]:443", "[::1]:443", "example.org:443", "203.0.113.1:443"} {
		if LANEndpoint(addr) == nil {
			t.Errorf("accepted %q", addr)
		}
	}
}

func listenNode(t *testing.T, n *testNode) {
	t.Helper()
	c, err := NewTLS(n.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", n.sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, ln, c, n.view.PeerHandler()) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func TestThreeNodeDiscoveryAndRevocation(t *testing.T) {
	nodes := []*testNode{newNode(t, 1), newNode(t, 2), newNode(t, 3)}
	paths := map[string]string{}
	for _, n := range nodes {
		paths[n.endpoint] = n.sock
	}
	for _, n := range nodes {
		for _, other := range nodes {
			if n != other {
				enroll(t, n, other, time.Now())
			}
		}
		n.view.dial = func(ctx context.Context, _, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", paths[addr])
		}
		listenNode(t, n)
	}
	observe := func(n *testNode) []Observation {
		t.Helper()
		w := httptest.NewRecorder()
		n.view.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/federation", nil))
		var rows []Observation
		if w.Code != 200 || strings.Contains(w.Body.String(), "local-only detail") || json.Unmarshal(w.Body.Bytes(), &rows) != nil {
			t.Fatalf("unexpected inventory: %s", w.Body.String())
		}
		return rows
	}
	for _, n := range nodes {
		seen := map[string]bool{}
		for _, r := range observe(n) {
			if !r.Reachable || r.LastSeen == nil || r.Node == nil {
				t.Fatal("missing peer response")
			}
			seen[r.Node.NodeID] = true
		}
		if len(seen) != 2 || seen[n.id.NodeID] {
			t.Fatal("wrong inventory membership")
		}
	}
	a, b := nodes[0], nodes[1]
	if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	rows := observe(a)
	offline := []string{}
	for _, r := range rows {
		if !r.Reachable {
			if r.LastSeen == nil || r.Node == nil {
				t.Fatal("lost last observation")
			}
			offline = append(offline, r.Peer.NodeID)
		}
	}
	if !reflect.DeepEqual(offline, []string{b.id.NodeID}) {
		t.Fatalf("offline = %v", offline)
	}
	if len(observe(b)) != 1 {
		t.Fatal("revoked node still displayed")
	}
	// Direct A's request for C to B's socket. The pinned client must reject
	// the unexpected server even though both keys were enrolled at A.
	paths[nodes[2].endpoint] = b.sock
	if _, err := a.view.fetch(context.Background(), Peer{NodeID: nodes[2].id.NodeID, Fingerprint: nodes[2].id.Fingerprint, Endpoint: nodes[2].endpoint}); err == nil {
		t.Fatal("wrong server accepted")
	}
}

func TestCertificateRenewalKeepsPinAndHonorsRevocation(t *testing.T) {
	source, peer := newNode(t, 1), newNode(t, 2)
	now := time.Now()
	enroll(t, source, peer, now)
	cfg, err := NewTLS(source.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := x509.ParseCertificate(first.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	cached, err := cfg.GetCertificate(nil)
	if err != nil || cached != first {
		t.Fatal("reissued a fresh certificate", err)
	}
	// Change only the renewal scheduler's cached expiry. The old signed DER
	// and the verifier's copy of that certificate retain the real validity.
	first.Leaf.NotAfter = now.Add(20 * time.Minute)
	fresh, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	current, err := x509.ParseCertificate(fresh.Certificate[0])
	if err != nil || current.SerialNumber.Cmp(previous.SerialNumber) == 0 {
		t.Fatal("certificate was not renewed", err)
	}
	verify := func(cert *x509.Certificate, at time.Time) error {
		_, err := authenticate(peer.dir, source.id.Fingerprint, []*x509.Certificate{cert}, at)
		return err
	}
	if err := verify(current, now); err != nil {
		t.Fatal(err)
	}
	if verify(previous, previous.NotAfter) == nil {
		t.Fatal("expired certificate accepted")
	}
	if err := Revoke(peer.dir, source.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if verify(current, now) == nil || verify(previous, now) == nil {
		t.Fatal("revoked identity retained access")
	}
}
