package federation

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"reflect"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
)

// The seams in this file let the same federation code run in two ways: in one
// process that owns the state directory and the private key (the default,
// and what every test in this package uses), or in the unprivileged network
// process, which has neither and asks the main process (docs/PRIVSEP.md).

// Keys gives the federation code this node's identity and its signatures.
type Keys interface {
	// Public returns the node ID, public key and fingerprint.
	Public() (*identity.Identity, error)
	// Signing is Public, but fails unless the key can be used to sign now.
	Signing() (*identity.Identity, error)
	// Sign signs one discovery or pairing message.
	Sign(message []byte) ([]byte, error)
	// Certificate returns a fresh TLS certificate for this node.
	Certificate(now time.Time) (*tls.Certificate, error)
}

// CertificateLifetime is how long a node's TLS certificate is valid.
const CertificateLifetime = 24 * time.Hour

// FileKeys reads the identity and the private key from a state directory.
type FileKeys struct{ Dir string }

func (k FileKeys) Public() (*identity.Identity, error) { return identity.Existing(k.Dir) }
func (k FileKeys) Signing() (*identity.Identity, error) {
	id, _, err := identity.Signer(k.Dir)
	return id, err
}
func (k FileKeys) Sign(message []byte) ([]byte, error) {
	_, key, err := identity.Signer(k.Dir)
	if err != nil {
		return nil, err
	}
	return ed25519.Sign(key, message), nil
}
func (k FileKeys) Certificate(now time.Time) (*tls.Certificate, error) {
	id, key, err := identity.Signer(k.Dir)
	if err != nil {
		return nil, err
	}
	der, leaf, err := NodeCertificate(id, key, now)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

// NodeCertificate builds the self-signed certificate a node presents: its
// node ID as the subject, valid from a minute ago for CertificateLifetime.
func NodeCertificate(id *identity.Identity, key crypto.Signer, now time.Time) ([]byte, *x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, nil, err
	}
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: id.NodeID}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(CertificateLifetime), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, id.PublicKey, key)
	return der, leaf, err
}

// HandshakeSigner adapts a function that signs TLS handshake input to the
// crypto.Signer a tls.Certificate needs.
type HandshakeSigner struct {
	Key  ed25519.PublicKey
	With func(message []byte) ([]byte, error)
}

func (s HandshakeSigner) Public() crypto.PublicKey { return s.Key }
func (s HandshakeSigner) Sign(_ io.Reader, message []byte, opts crypto.SignerOpts) ([]byte, error) {
	if opts != nil && opts.HashFunc() != crypto.Hash(0) {
		return nil, errors.New("ed25519 signs the message itself")
	}
	return s.With(message)
}

// Registry changes the peer registry. The network process cannot write the
// file; it asks the main process, which checks each change again.
type Registry interface {
	// FinishEnrollment can close only a completed direct enrollment window.
	FinishEnrollment(window int64, pin string) (bool, error)
	// Add enrolls a direct peer under the exact permission that opened
	// the request. The registry independently verifies the window.
	Add(peer Peer, window int64) error
	// AddIntroduced enrolls a peer vouched for by an enrolled server;
	// already reports that this very key and node were enrolled before.
	AddIntroduced(peer Peer, window int64) (already bool, err error)
	// RemoveIntroduced takes back a peer that introducer by added.
	RemoveIntroduced(pin, node, by string) (removed bool, err error)
	// MoveEndpoint records a new address for the enrolled peer with this
	// key and node ID. It never adds a peer or changes a key.
	MoveEndpoint(pin, node, endpoint string) (changed bool, err error)
}

// Registry errors that callers test for.
var (
	ErrEnrolled       = errEnrolled
	ErrPeerLimit      = errPeerLimit
	ErrLocked         = errLocked
	ErrDirectRequired = errors.New("this server needs a fresh direct pairing")
	// ErrNotEnrolled: the registry has no peer with that key and node ID.
	ErrNotEnrolled = errors.New("not an enrolled peer")
)

// FileRegistry edits peers.json in a state directory.
type FileRegistry struct{ Dir string }

func (f FileRegistry) Add(peer Peer, window int64) error {
	return edit(f.Dir, func(reg registry) error {
		if peer.IntroducedBy != "" {
			return ErrDirectRequired
		}
		if window == 0 || window != PairingWindowID(f.Dir) {
			return errLocked
		}
		return reg.add(peer)
	})
}

func (f FileRegistry) AddIntroduced(peer Peer, window int64) (bool, error) {
	already := false
	err := edit(f.Dir, func(reg registry) error {
		if window == 0 || window != PairingWindowID(f.Dir) {
			return errLocked
		}
		by, linked := reg.Peers[peer.IntroducedBy]
		if !linked || peer.IntroducedBy == peer.Fingerprint {
			return ErrNotEnrolled
		}
		if old, ok := reg.Peers[peer.Fingerprint]; ok && old.NodeID == peer.NodeID {
			already = true
			return nil
		}
		// Node keys stay private to the registry writer. A known identity
		// absent from the current links must be approved directly again,
		// even after a restart or a change of introducer.
		book, exists, err := readNodeKeys(f.Dir)
		if err != nil {
			return err
		}
		if !exists || book.Keys[by.NodeID] != by.Fingerprint || book.Keys[peer.NodeID] != "" {
			return ErrDirectRequired
		}
		for _, pin := range book.Keys {
			if pin == peer.Fingerprint {
				return ErrDirectRequired
			}
		}
		return reg.add(peer)
	})
	return already, err
}
func (f FileRegistry) RemoveIntroduced(pin, node, by string) (bool, error) {
	removed := false
	err := edit(f.Dir, func(reg registry) error {
		if old, ok := reg.Peers[pin]; ok && old.IntroducedBy == by && old.NodeID == node {
			delete(reg.Peers, pin)
			removed = true
		}
		return nil
	})
	return removed, err
}

func (f FileRegistry) MoveEndpoint(pin, node, endpoint string) (bool, error) {
	if LANEndpoint(endpoint) != nil {
		return false, errors.New("expected a private LAN address")
	}
	changed := false
	err := edit(f.Dir, func(reg registry) error {
		old, ok := reg.Peers[pin]
		if !ok || old.NodeID != node {
			return ErrNotEnrolled
		}
		if old.Endpoint != endpoint {
			old.Endpoint = endpoint
			reg.Peers[pin] = old
			changed = true
		}
		return nil
	})
	return changed && err == nil, err
}

// ValidPeer reports whether a registry entry has the shape the registry
// reader accepts. The main process uses it on what the network process sends.
func ValidPeer(p Peer) bool {
	return pinPattern.MatchString(p.Fingerprint) && nodePattern.MatchString(p.NodeID) && LANEndpoint(p.Endpoint) == nil &&
		(p.IntroducedBy == "" || pinPattern.MatchString(p.IntroducedBy)) && p.Added >= 0
}

// MetricsSource is what the federation code needs from the sampler.
type MetricsSource interface {
	Epoch() string
	Since() int64
	Current() *metrics.Current
	Static() metrics.Static
	Series(res string) *metrics.Series
}

func (o *Overview) keys() Keys {
	if o.Keys != nil {
		return o.Keys
	}
	return FileKeys{o.dir}
}

func (o *Overview) registry() Registry {
	if o.Registry != nil {
		return o.Registry
	}
	return FileRegistry{o.dir}
}

func (o *Overview) tls(pin string) (*tls.Config, error) {
	return newTLS(o.keys(), o.dir, pin, pin == "", true)
}

func (o *Overview) pairTLS(pin string) (*tls.Config, error) {
	return newTLS(o.keys(), o.dir, pin, false, false)
}

// LocalNode returns this server's /v1/node answer.
func (o *Overview) LocalNode(ctx context.Context) (Node, bool) { return o.local(ctx) }

// LocalMetrics returns this server's /v1/metrics answer.
func (o *Overview) LocalMetrics(res string, since uint64, epoch string, static, series bool) NodeMetrics {
	return o.localMetrics(res, since, epoch, static, series)
}

// Dir is the directory the registry and the public identity are read from.
func (o *Overview) Dir() string { return o.dir }

// ApprovedPeerReply is the one enrollment message still needed when a
// receiver locks just after approving a peer. The caller must first apply
// SignableMessage and use the authoritative registry, never the mirror.
func ApprovedPeerReply(dir string, body []byte) bool {
	var m pairMessage
	if json.Unmarshal(body, &m) != nil || m.Proto != pairProtocol || m.Type != "approved" || !pinPattern.MatchString(m.To) {
		return false
	}
	peers, err := Peers(dir)
	_, paired := peers[m.To]
	return err == nil && paired
}

// SignableMessage reports whether body is a discovery or pairing message:
// the only things, besides TLS handshakes, that the main process signs for
// the network process. Enrollment invitations are deliberately not included.
//
// The body must be one JSON object whose keys are spelt exactly as this
// build writes them for that protocol, each at most once. That keeps every
// signable body apart from an enrollment invitation: the invitation reader
// needs "Protocol", "Public" and "Recipient" (matched without regard to case),
// and no key of a discovery or pairing message matches those names, so an
// invitation built from a signable body always has an empty protocol and is
// refused. The bytes themselves are signed unchanged.
func SignableMessage(body []byte) bool {
	if len(body) == 0 || len(body) > MaxSignedMessage {
		return false
	}
	fields, ok := objectFields(body)
	if !ok {
		return false
	}
	var proto string
	if json.Unmarshal(fields["proto"], &proto) != nil {
		return false
	}
	var allowed map[string]bool
	var into any
	switch proto {
	case discoverProtocol:
		allowed, into = announcementKeys, &announcement{}
	case pairProtocol:
		allowed, into = pairMessageKeys, &pairMessage{}
	default:
		return false
	}
	for key := range fields {
		if !allowed[key] {
			return false
		}
	}
	// Every value must also have the type this build reads it as.
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	return d.Decode(into) == nil
}

// The keys this build writes in a signed announcement and a pairing message.
var (
	announcementKeys = jsonKeys(announcement{})
	pairMessageKeys  = jsonKeys(pairMessage{})
)

func jsonKeys(v any) map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeOf(v)
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		keys[name] = true
	}
	return keys
}

// objectFields reads body as exactly one JSON object and returns its values
// by key, as written. A repeated key, a non-object or trailing data fails.
func objectFields(body []byte) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(body))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		t, err := d.Token()
		key, isKey := t.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var value json.RawMessage
		if _, seen := fields[key]; seen || d.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

// MaxSignedMessage bounds a discovery or pairing message before signing.
const MaxSignedMessage = 8 << 10

// SaveAddress stores the cluster address in dir.
func SaveAddress(dir, addr string) error {
	if err := LANEndpoint(addr); err != nil {
		return err
	}
	return writeAddress(dir, addr)
}

// State file names shared with the main process's copy for the network process.
const (
	RegistryFile = "peers.json"
	AddressFile  = "peer-address"
	PairingFile  = "pairing.json"
	LockFile     = lockFile
)
