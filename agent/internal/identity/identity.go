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
	"path/filepath"
	"regexp"
	"syscall"
	"time"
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
	// Warnings lists non-fatal findings, such as a filesystem that cannot
	// enforce mode 0600 on the key file.
	Warnings []string
}

type record struct {
	Version   int    `json:"version"`
	NodeID    string `json:"node_id"`
	PublicKey string `json:"public_key"` // base64 (standard) of the raw 32-byte key
	CreatedAt string `json:"created_at"` // RFC 3339, UTC
}

// LoadOrCreate returns the identity stored in dir, creating it on first run.
// created is true when this call made a new identity.
func LoadOrCreate(dir string) (id *Identity, created bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}

	id, err = load(dir)
	if err == nil {
		return id, false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, err
	}

	// No identity.json. Any node.key here is the leftover of a creation that
	// crashed before committing, so it was never used and can be replaced.
	id, err = create(dir)
	if err != nil {
		return nil, false, err
	}
	return id, true, nil
}

// Existing loads a previously initialized identity and never creates a replacement.
func Existing(dir string) (*Identity, error) { return load(dir) }

func load(dir string) (*Identity, error) {
	raw, err := os.ReadFile(filepath.Join(dir, RecordFile))
	if err != nil {
		return nil, err // ErrNotExist is meaningful to the caller
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, RecordFile, err)
	}
	if r.Version != recordVersion {
		return nil, fmt.Errorf("%w: unsupported record version %d", ErrCorrupt, r.Version)
	}
	if !uuidRE.MatchString(r.NodeID) {
		return nil, fmt.Errorf("%w: node id %q is not a version 4 UUID", ErrCorrupt, r.NodeID)
	}
	pubBytes, err := base64.StdEncoding.DecodeString(r.PublicKey)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: public key in %s is invalid", ErrCorrupt, RecordFile)
	}
	created, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("%w: created_at: %v", ErrCorrupt, err)
	}

	keyPath := filepath.Join(dir, KeyFile)
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, KeyFile, err)
	}
	priv, err := parseKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, KeyFile, err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	if !pub.Equal(ed25519.PublicKey(pubBytes)) {
		return nil, fmt.Errorf("%w: %s does not match the public key in %s", ErrCorrupt, KeyFile, RecordFile)
	}

	id := &Identity{
		NodeID:      r.NodeID,
		PublicKey:   pub,
		Fingerprint: fingerprint(pub),
		CreatedAt:   created.UTC(),
	}
	if w := enforceKeyMode(keyPath); w != "" {
		id.Warnings = append(id.Warnings, w)
	}
	return id, nil
}

func create(dir string) (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	nodeID, err := newUUID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Truncate(time.Second)

	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	keyPath := filepath.Join(dir, KeyFile)
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return nil, err
	}

	rec, err := json.MarshalIndent(record{
		Version:   recordVersion,
		NodeID:    nodeID,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		CreatedAt: now.Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(dir, RecordFile), append(rec, '\n'), 0o644); err != nil {
		return nil, err
	}

	id := &Identity{NodeID: nodeID, PublicKey: pub, Fingerprint: fingerprint(pub), CreatedAt: now}
	if w := enforceKeyMode(keyPath); w != "" {
		id.Warnings = append(id.Warnings, w)
	}
	return id, nil
}

// Signer loads an established identity for authenticated peer operations.
// It never initializes state. Refuse keys on storage with broad permissions.
func Signer(dir string) (*Identity, ed25519.PrivateKey, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, nil, err
	}
	owned := func(st os.FileInfo) bool { return st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) }
	if !st.IsDir() || !owned(st) || st.Mode().Perm()&0077 != 0 {
		return nil, nil, errors.New("peer operations require a private owned identity directory")
	}
	keyPath := filepath.Join(dir, KeyFile)
	for _, path := range []string{keyPath, filepath.Join(dir, RecordFile)} {
		entry, err := os.Lstat(path)
		if err != nil || !entry.Mode().IsRegular() || !owned(entry) {
			return nil, nil, errors.New("invalid identity file or ownership")
		}
		if path == keyPath && entry.Mode().Perm()&0077 != 0 {
			return nil, nil, errors.New("identity key permissions are too broad for enrollment")
		}
	}
	id, err := load(dir)
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	key, err := parseKey(raw)
	if err != nil {
		return nil, nil, err
	}
	if !key.Public().(ed25519.PublicKey).Equal(id.PublicKey) {
		return nil, nil, errors.New("identity changed while loading")
	}
	return id, key, nil
}

func parseKey(keyPEM []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("not an ed25519 key")
	}
	return priv, nil
}

// enforceKeyMode makes sure the key file is not readable by group or others.
// It returns a warning when the filesystem will not let it. The boot disk may
// be FAT, which has no per-file modes.
func enforceKeyMode(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "cannot check private key permissions: " + err.Error()
	}
	if st.Mode().Perm()&0o077 == 0 {
		return ""
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "private key permissions are wider than 0600 and could not be changed: " + err.Error()
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 {
		return "private key permissions are wider than 0600 and this filesystem does not enforce them"
	}
	return ""
}

// writeFileAtomic writes data to a temporary file in the same directory,
// flushes it to disk, then renames it into place and flushes the directory.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	// Filesystems without per-file modes (FAT) refuse this; callers check the
	// resulting mode with enforceKeyMode.
	_ = tmp.Chmod(perm)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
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
