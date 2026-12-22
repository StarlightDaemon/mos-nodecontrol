// Package federation implements bilateral enrollment and pinned read-only peer access.
package federation

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
)

const inviteLifetime = 10 * time.Minute
const protocol = "mos-nodecontrol/enroll/1"

var pinPattern = regexp.MustCompile("^[a-f0-9]{64}$")
var nodePattern = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$")

// LANEndpoint requires a literal private unicast address to prevent DNS changes,
// redirects or wildcard binds from extending trust outside the chosen LAN.
func LANEndpoint(value string) error {
	a, err := netip.ParseAddrPort(value)
	if err != nil || !a.Addr().IsPrivate() || a.Addr().Zone() != "" || a.Port() == 0 {
		return errors.New("expected a private LAN address and nonzero port")
	}
	return nil
}

type Peer struct {
	NodeID      string `json:"node_id"`
	Fingerprint string `json:"fingerprint"`
	Endpoint    string `json:"endpoint"`
	// IntroducedBy is the fingerprint of the cluster member that vouched for
	// this peer, empty when an administrator paired it here. Added is when it
	// was enrolled (Unix seconds). Both arrived with registry version 2.
	IntroducedBy string `json:"introduced_by,omitempty"`
	Added        int64  `json:"added,omitempty"`
}

// same compares the identity of two registry entries, ignoring how and when
// they were added.
func (p Peer) same(q Peer) bool {
	return p.NodeID == q.NodeID && p.Fingerprint == q.Fingerprint && p.Endpoint == q.Endpoint
}

const maxPeers = 32

// Versions 1 and 2 are read as summary-only. Once an access decision is
// saved, older binaries must refuse the registry instead of ignoring it.
const registryVersion = 3

var errEnrolled = errors.New("peer already enrolled; revoke before replacing")
var errPeerLimit = errors.New("peer limit reached")

func (r registry) add(peer Peer) error {
	if len(r.Peers) >= maxPeers {
		return errPeerLimit
	}
	for _, old := range r.Peers {
		if old.Fingerprint == peer.Fingerprint || old.NodeID == peer.NodeID {
			return errEnrolled
		}
	}
	r.Peers[peer.Fingerprint] = peer
	return nil
}

type invitation struct {
	Protocol  string
	Peer      Peer
	Public    ed25519.PublicKey
	Recipient string
	Issued    int64
	Nonce     []byte
}

type envelope struct {
	Body      []byte
	Signature []byte
}

func Invite(dir, endpoint, recipient string, now time.Time) (string, error) {
	if PairingLocked(dir) {
		return "", errLocked
	}
	if err := LANEndpoint(endpoint); err != nil {
		return "", err
	}
	id, key, err := identity.Signer(dir)
	if err != nil {
		return "", err
	}
	if !pinPattern.MatchString(recipient) || recipient == id.Fingerprint {
		return "", errors.New("expected a different node's fingerprint")
	}
	n := make([]byte, 32)
	if _, err := rand.Read(n); err != nil {
		return "", err
	}
	inv := invitation{protocol, Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: endpoint}, id.PublicKey, recipient, now.Unix(), n}
	body, err := json.Marshal(inv)
	if err != nil {
		return "", err
	}
	packet, err := json.Marshal(envelope{body, ed25519.Sign(key, body)})
	return base64.RawURLEncoding.EncodeToString(packet), err
}

type registry struct {
	persisted bool
	Version   int             `json:"version"`
	Peers     map[string]Peer `json:"peers"`
	// Remember consumed invites until expiration, including after revocation.
	Consumed map[string]int64      `json:"consumed"`
	Access   map[string]LinkAccess `json:"access"`
}

// The agent has one local registry. Do not let a burst of our own saves
// exhaust every checked read attempt. Protect only the file read and the
// final rename, never a callback, network request, decode or fsync.
// The file lock still serializes writers across processes. Keep checking
// the descriptor on every read because other processes can replace files.
var registryPublication sync.RWMutex

func registryBytes(dir string) ([]byte, error) {
	registryPublication.RLock()
	defer registryPublication.RUnlock()
	return readPrivateFile(dir, RegistryFile, 1<<20)
}

func publishRegistry(dir, temporary string) error {
	registryPublication.Lock()
	defer registryPublication.Unlock()
	return os.Rename(temporary, filepath.Join(dir, RegistryFile))
}

func read(dir string) (registry, error) {
	r := registry{Version: registryVersion, Peers: map[string]Peer{}, Consumed: map[string]int64{}, Access: map[string]LinkAccess{}}
	b, err := registryBytes(dir)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return registry{}, err
	}
	var saved registry
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if !jsoncheck.UniqueKeys(b) || d.Decode(&saved) != nil {
		return registry{}, errUnsafeState
	}
	if saved.Version < 1 || saved.Version > registryVersion || saved.Peers == nil || saved.Consumed == nil || len(saved.Peers) > maxPeers {
		return registry{}, errors.New("invalid peer registry")
	}
	if saved.Version < registryVersion {
		saved.Access = map[string]LinkAccess{}
	} else if saved.Access == nil || len(saved.Access) != len(saved.Peers) {
		return registry{}, errors.New("invalid peer access list")
	}
	ids := map[string]bool{}
	for pin, peer := range saved.Peers {
		if pin != peer.Fingerprint || !ValidPeer(peer) || ids[peer.NodeID] {
			return registry{}, errors.New("invalid pinned peer")
		}
		ids[peer.NodeID] = true
		if saved.Version == registryVersion && !saved.Access[pin].valid(peer) {
			return registry{}, errors.New("invalid peer access decision")
		}
	}
	saved.persisted = true
	return saved, nil
}

func Peers(dir string) (map[string]Peer, error) {
	r, err := read(dir)
	return r.Peers, err
}

// Serialize the local operator, the network helper and lock changes on the
// same file. Opening a request before a lock cannot authorize a later add.
func withRegistryLock(dir string, fn func() error) error {
	lock, err := os.OpenFile(filepath.Join(dir, "peers.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn()
}

func edit(dir string, fn func(registry) error) error {
	return withRegistryLock(dir, func() error { return editLocked(dir, fn) })
}

func editLocked(dir string, fn func(registry) error) error {
	r, err := read(dir)
	if err != nil {
		return err
	}
	before := maps.Clone(r.Peers)
	previous := maps.Clone(r.Access)
	if err := fn(r); err != nil {
		return err
	}
	for pin, p := range r.Peers {
		if old, exists := before[pin]; (!exists || old.NodeID != p.NodeID) && PairingLocked(dir) {
			return errLocked
		}
		if before[pin].NodeID != p.NodeID || r.Access[pin].Review == "" {
			// Permissions are never supplied by a peer, including an
			// introducer, or inherited on reenrollment of the same key.
			r.Access[pin] = newAccess(p, Permissions{})
		}
	}
	for pin := range r.Access {
		if _, exists := r.Peers[pin]; !exists {
			delete(r.Access, pin)
		}
	}
	// Do not commit a registry too large to read on the next check.
	saved := r
	saved.Version = registryVersion
	raw, err := json.Marshal(saved)
	raw = append(raw, '\n')
	if err != nil || !jsoncheck.UniqueKeys(raw) {
		return errUnsafeState
	}
	// A node ID stays tied to the key it was first enrolled with (D-041).
	required := r.persisted && r.Version >= 3
	if !required || !restrictsLinks(before, previous, r) {
		if err := bindNodeKeys(dir, before, r.Peers, required); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".peers-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := publishRegistry(dir, tmp.Name()); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Accept is an explicit local operator action. expected is the fingerprint
// obtained independently from the sending node's local status page.
func Accept(dir, expected, packet string, now time.Time) error {
	return accept(dir, expected, packet, now, false)
}

// AcceptMatching permits a retry after only one administrator received confirmation.
func AcceptMatching(dir, expected, packet string, now time.Time) error {
	return accept(dir, expected, packet, now, true)
}
func accept(dir, expected, packet string, now time.Time, matching bool) error {
	if PairingLocked(dir) {
		return errLocked
	}
	if len(packet) > 8192 {
		return errors.New("invitation too large")
	}
	id, _, err := identity.Signer(dir)
	if err != nil {
		return err
	}
	raw, err := base64.RawURLEncoding.DecodeString(packet)
	if err != nil {
		return errors.New("invalid invitation encoding")
	}
	var env envelope
	var inv invitation
	if json.Unmarshal(raw, &env) != nil || json.Unmarshal(env.Body, &inv) != nil || len(inv.Public) != ed25519.PublicKeySize || !ed25519.Verify(inv.Public, env.Body, env.Signature) {
		return errors.New("invalid signed invitation")
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(inv.Public))
	if inv.Protocol != protocol || inv.Recipient != id.Fingerprint || pin != expected || inv.Peer.Fingerprint != pin || pin == id.Fingerprint || len(inv.Nonce) != 32 || !nodePattern.MatchString(inv.Peer.NodeID) || inv.Peer.NodeID == id.NodeID {
		return errors.New("invitation identity mismatch")
	}
	if err := LANEndpoint(inv.Peer.Endpoint); err != nil {
		return err
	}
	issued := time.Unix(inv.Issued, 0)
	expiry := issued.Add(inviteLifetime)
	if now.Before(issued) || !now.Before(expiry) {
		return errors.New("invitation outside validity window")
	}
	digest := sha256.Sum256(env.Body)
	token := hex.EncodeToString(digest[:])
	return edit(dir, func(r registry) error {
		for hash, expires := range r.Consumed {
			if expires <= now.Unix() {
				delete(r.Consumed, hash)
			}
		}
		if matching && r.Peers[pin].same(inv.Peer) {
			r.Consumed[token] = expiry.Unix()
			return nil
		}
		if _, used := r.Consumed[token]; used {
			return errors.New("invitation already used")
		}
		peer := Peer{NodeID: inv.Peer.NodeID, Fingerprint: pin, Endpoint: inv.Peer.Endpoint, Added: now.Unix()}
		if err := r.add(peer); err != nil {
			return err
		}
		r.Consumed[token] = expiry.Unix()
		return nil
	})
}

func Revoke(dir, pin string) error {
	if !pinPattern.MatchString(pin) {
		return errors.New("invalid fingerprint")
	}
	return edit(dir, func(r registry) error {
		if _, ok := r.Peers[pin]; !ok {
			return errors.New("peer is not enrolled")
		}
		delete(r.Peers, pin)
		return nil
	})
}
