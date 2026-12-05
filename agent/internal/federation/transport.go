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
// selects a client connection to exactly one enrolled node. With an empty pin
// it is the server side: the handshake accepts any well-formed self-signed
// Ed25519 client certificate, and each route decides whether the caller must
// be enrolled (see Overview.PeerHandler). Session tickets are disabled so
// every connection checks the current registry.
func NewTLS(dir, expectedPin string) (*tls.Config, error) {
	return newTLS(dir, expectedPin, expectedPin == "", true)
}

// NewPairTLS is the client side for the pairing routes, where the server is
// not enrolled yet. A nonempty expectedPin still pins the server's key.
func NewPairTLS(dir, expectedPin string) (*tls.Config, error) {
	return newTLS(dir, expectedPin, false, false)
}

func newTLS(dir, expectedPin string, server, enrolled bool) (*tls.Config, error) {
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
			if server || !enrolled {
				pin, _, _, err := certificatePin(cs.PeerCertificates, time.Now())
				if err == nil && expectedPin != "" && pin != expectedPin {
					err = errors.New("unexpected peer key")
				}
				return err
			}
			_, err := authenticate(dir, expectedPin, cs.PeerCertificates, time.Now())
			return err
		},
	}
	if expectedPin != "" && !pinPattern.MatchString(expectedPin) {
		return nil, errors.New("invalid expected peer pin")
	}
	if server {
		c.ClientAuth = tls.RequireAnyClientCert
	} else {
		// VerifyConnection authenticates the exact key (and, for enrolled
		// traffic, the registered node ID).
		c.InsecureSkipVerify = true
	}
	return c, nil
}

// certificatePin checks the shape of a peer certificate and returns the
// fingerprint of its key, the key and its common name. It says nothing about
// enrollment.
func certificatePin(chain []*x509.Certificate, now time.Time) (string, ed25519.PublicKey, string, error) {
	if len(chain) != 1 {
		return "", nil, "", errors.New("expected one peer certificate")
	}
	c := chain[0]
	key, ok := c.PublicKey.(ed25519.PublicKey)
	if !ok || now.Before(c.NotBefore) || !now.Before(c.NotAfter) || c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) != nil {
		return "", nil, "", errors.New("invalid peer certificate")
	}
	return fmt.Sprintf("%x", sha256.Sum256(key)), key, c.Subject.CommonName, nil
}

func authenticate(dir, expected string, chain []*x509.Certificate, now time.Time) (Peer, error) {
	pin, _, name, err := certificatePin(chain, now)
	if err != nil {
		return Peer{}, err
	}
	if expected != "" && expected != pin {
		return Peer{}, errors.New("unexpected peer key")
	}
	peers, err := Peers(dir)
	if err != nil {
		return Peer{}, err
	}
	p, ok := peers[pin]
	if !ok || name != p.NodeID {
		return Peer{}, errors.New("unknown or revoked peer")
	}
	return p, nil
}
