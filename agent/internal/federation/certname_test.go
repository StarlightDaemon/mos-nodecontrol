package federation

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

// An enrolled key is tied to the node ID it was enrolled under: a
// certificate made with that key that names another node ID is not that
// server (transport.go, authenticate). A takes its own enrolled key and
// presents a certificate naming C, which B also knows.
func TestEnrolledKeyWithAnotherNodeIDIsRefused(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, a, b)
	pair(t, c, b)
	own, key, err := identity.Signer(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	claimed := *own
	claimed.NodeID = c.id.NodeID
	der, leaf, err := NodeCertificate(&claimed, key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	forged := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	call := func(cert *tls.Certificate) int {
		t.Helper()
		cfg, err := NewPairTLS(a.dir, "")
		if err != nil {
			t.Fatal(err)
		}
		if cert != nil {
			cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
		}
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DialContext: a.lan.dial(a.ip), DisableKeepAlives: true}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		status, _, _, err := exchange(ctx, client, http.MethodGet, "https://"+b.endpoint+"/v1/node", nil)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	if status := call(nil); status != http.StatusOK {
		t.Fatalf("A's own certificate: %d", status)
	}
	if status := call(forged); status != http.StatusForbidden {
		t.Fatalf("A's key in a certificate naming C: %d", status)
	}
	// The same check on the side that connects: B, expecting A's key,
	// refuses it under C's name, and takes it under A's.
	pin := a.id.Fingerprint
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authenticate(b.dir, pin, []*x509.Certificate{parsed}, time.Now()); err == nil {
		t.Fatal("the outbound check took A's key under C's name")
	}
	ownDER, _, err := NodeCertificate(own, key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ownLeaf, err := x509.ParseCertificate(ownDER)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := authenticate(b.dir, pin, []*x509.Certificate{ownLeaf}, time.Now()); err != nil || p.NodeID != a.id.NodeID {
		t.Fatalf("the outbound check refused A itself: %+v %v", p, err)
	}
}
