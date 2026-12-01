package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

// NewTLS creates a mutually authenticated transport. A nonempty expectedPin
// selects a client connection to exactly one node. Session tickets are disabled
// so every connection checks the current registry.
func NewTLS(dir, expectedPin string) (*tls.Config, error) {
	id, key, err := identity.Signer(dir)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	var cert *tls.Certificate
	getCert := func() (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if cert != nil && now.Add(time.Hour).Before(cert.Leaf.NotAfter) {
			return cert, nil
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
		if err != nil {
			return nil, err
		}
		leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: id.NodeID}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, id.PublicKey, key)
		if err != nil {
			return nil, err
		}
		cert = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
		return cert, nil
	}
	c := &tls.Config{MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
		GetCertificate:       func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return getCert() },
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return getCert() },
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := authenticate(dir, expectedPin, cs.PeerCertificates, time.Now())
			return err
		},
	}
	if expectedPin == "" {
		c.ClientAuth = tls.RequireAnyClientCert
	} else {
		if !pinPattern.MatchString(expectedPin) {
			return nil, errors.New("invalid expected peer pin")
		}
		// VerifyConnection authenticates the exact enrolled key and node ID.
		c.InsecureSkipVerify = true
	}
	return c, nil
}

func authenticate(dir, expected string, chain []*x509.Certificate, now time.Time) (Peer, error) {
	if len(chain) != 1 {
		return Peer{}, errors.New("expected one peer certificate")
	}
	c := chain[0]
	key, ok := c.PublicKey.(ed25519.PublicKey)
	if !ok || now.Before(c.NotBefore) || !now.Before(c.NotAfter) || c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) != nil {
		return Peer{}, errors.New("invalid peer certificate")
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(key))
	if expected != "" && expected != pin {
		return Peer{}, errors.New("unexpected peer key")
	}
	peers, err := Peers(dir)
	if err != nil {
		return Peer{}, err
	}
	p, ok := peers[pin]
	if !ok || c.Subject.CommonName != p.NodeID {
		return Peer{}, errors.New("unknown or revoked peer")
	}
	return p, nil
}
