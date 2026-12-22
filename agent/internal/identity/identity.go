// Package identity creates and persists the node's identity: a random UUID
// and an ed25519 keypair.
//
// Files in the state directory:
//
//	identity.json  public record (node id, public key, creation time)
//	node.key       private key, PKCS#8 PEM, mode 0600
//
// identity.json is written last and acts as the commit marker. If it exists
// but the key is missing or does not match, the identity is reported as
// corrupt and is never regenerated: silently replacing a node's identity
// would break every future peer that has pinned it.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"golang.org/x/sys/unix"
)

// File names inside the state directory.
const (
	RecordFile = "identity.json"
	KeyFile    = "node.key"

	recordVersion = 1
)

// ErrCorrupt means an identity record exists but cannot be used.
var ErrCorrupt = errors.New("node identity is present but unusable")

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Identity is a loaded node identity. The private key stays inside this
// package's files; only the public half is exposed.
type Identity struct {
	NodeID      string
	PublicKey   ed25519.PublicKey
	Fingerprint string // lowercase hex SHA-256 of the public key
	CreatedAt   time.Time
	// Warnings lists non-fatal findings for the health report. Unsafe
	// identity storage is an error.
	Warnings []string
}

type record struct {
	Version   int    `json:"version"`
	NodeID    string `json:"node_id"`
	PublicKey string `json:"public_key"` // base64 (standard) of the raw 32-byte key
	CreatedAt string `json:"created_at"` // RFC 3339, UTC
}

// LoadOrCreate is the only place allowed to initialize a fresh store.
// Serialize first use and recovery across processes on the directory.
func LoadOrCreate(path string) (*Identity, bool, error) {
	dir, err := openStore(path, true)
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, false, fmt.Errorf("cannot lock identity directory: %w", err)
	}
	id, err := readIdentity(dir, RecordFile, "", true)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, false, err
	}
	id, err = initialize(dir)
	return id, err == nil, err
}

// Existing is read-only. In particular, requests for a public identity
// must not trigger permission changes or key generation.
func Existing(dir string) (*Identity, error) {
	id, key, err := Signer(dir)
	clear(key)
	return id, err
}

// LoadExpected is used on startup for a remembered identity. Only repair
// permissions after checking the expected UUID and the full key pair.
func LoadExpected(path, node string) (*Identity, error) {
	if !uuidRE.MatchString(node) {
		return nil, ErrCorrupt
	}
	dir, err := openStore(path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readIdentity(dir, RecordFile, node, true)
}

// Signer checks and returns the same private key it read. It never
// initializes the store or changes permissions.
func Signer(path string) (*Identity, ed25519.PrivateKey, error) {
	dir, err := openStore(path, false)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	return readPair(dir, RecordFile, "", false)
}

func parseRecord(raw []byte) (*Identity, error) {
	var r record
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !jsoncheck.UniqueKeys(raw) || d.Decode(&r) != nil || r.Version != recordVersion || !uuidRE.MatchString(r.NodeID) {
		return nil, ErrCorrupt
	}
	pub, err := base64.StdEncoding.DecodeString(r.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(pub) != r.PublicKey {
		return nil, ErrCorrupt
	}
	created, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return nil, ErrCorrupt
	}
	return &Identity{NodeID: r.NodeID, PublicKey: pub, Fingerprint: fingerprint(pub), CreatedAt: created.UTC()}, nil
}

func readIdentity(dir *os.File, name, expected string, repair bool) (*Identity, error) {
	id, key, err := readPair(dir, name, expected, repair)
	clear(key)
	return id, err
}

func readPair(dir *os.File, name, expected string, repair bool) (*Identity, ed25519.PrivateKey, error) {
	rec, err := readEntry(dir, name, false)
	if err != nil {
		return nil, nil, err
	}
	defer rec.close()
	id, err := parseRecord(rec.data)
	if err != nil || expected != "" && expected != id.NodeID {
		return nil, nil, fmt.Errorf("%w: invalid or unexpected identity record", ErrCorrupt)
	}
	key, err := readEntry(dir, KeyFile, repair)
	if err != nil {
		// Only the missing public record denotes an uncommitted store.
		return nil, nil, fmt.Errorf("%w: missing or unsafe private key", ErrCorrupt)
	}
	defer key.close()
	priv, err := parseKey(key.data)
	if err != nil || !priv.Public().(ed25519.PublicKey).Equal(id.PublicKey) {
		clear(priv)
		return nil, nil, fmt.Errorf("%w: invalid or mismatched private key", ErrCorrupt)
	}
	if !rec.current(dir) || repair && key.restrict(dir) != nil ||
		!key.current(dir) || !rec.current(dir) || !stillHere(dir) {
		clear(priv)
		return nil, nil, ErrCorrupt
	}
	return id, priv, nil
}

func parseKey(keyPEM []byte) (ed25519.PrivateKey, error) {
	block, rest := pem.Decode(keyPEM)
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(rest) != 0 ||
		!bytes.Equal(pem.EncodeToMemory(block), keyPEM) {
		return nil, ErrCorrupt
	}
	defer clear(block.Bytes)
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, ErrCorrupt
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, ErrCorrupt
	}
	return priv, nil
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

func fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
