package identity

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestCreateThenReloadIsStable(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")

	first, created, err := LoadOrCreate(dir)
	if err != nil || !created {
		t.Fatalf("first run: created=%v err=%v", created, err)
	}
	if !uuidRE.MatchString(first.NodeID) {
		t.Fatalf("node id %q is not a v4 UUID", first.NodeID)
	}
	if len(first.PublicKey) != ed25519.PublicKeySize || len(first.Fingerprint) != 64 {
		t.Fatalf("bad key material: %+v", first)
	}

	second, created, err := LoadOrCreate(dir)
	if err != nil || created {
		t.Fatalf("second run: created=%v err=%v", created, err)
	}
	if second.NodeID != first.NodeID || second.Fingerprint != first.Fingerprint || !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("identity changed between runs:\n%+v\n%+v", first, second)
	}
}

func TestPrivateKeyMode(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")
	if _, _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %o, want 600", st.Mode().Perm())
	}
	if st, _ := os.Stat(dir); st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("state dir mode %o is open to group/others", st.Mode().Perm())
	}
}

func TestWidenedKeyModeIsTightened(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")
	if _, _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, KeyFile)
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	id, _, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(id.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", id.Warnings)
	}
	if st, _ := os.Stat(key); st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %o after reload, want 600", st.Mode().Perm())
	}
}

func TestMissingKeyIsCorruptAndNotRegenerated(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")
	first, _, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, KeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("want ErrCorrupt, got %v", err)
	}
	// The record must be untouched.
	raw, _ := os.ReadFile(filepath.Join(dir, RecordFile))
	if !strings.Contains(string(raw), first.NodeID) {
		t.Fatal("identity record was modified")
	}
	if _, err := os.Stat(filepath.Join(dir, KeyFile)); !os.IsNotExist(err) {
		t.Fatal("a key was regenerated for an existing identity")
	}
}

func TestMismatchedKeyIsCorrupt(t *testing.T) {
	a := filepath.Join(testutil.TempDir(t), "a")
	b := filepath.Join(testutil.TempDir(t), "b")
	for _, d := range []string{a, b} {
		if _, _, err := LoadOrCreate(d); err != nil {
			t.Fatal(err)
		}
	}
	other, _ := os.ReadFile(filepath.Join(b, KeyFile))
	if err := os.WriteFile(filepath.Join(a, KeyFile), other, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(a); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("want ErrCorrupt, got %v", err)
	}
}

func TestBadRecordsAreCorrupt(t *testing.T) {
	good := func(t *testing.T) (string, record) {
		dir := filepath.Join(testutil.TempDir(t), "state")
		id, _, err := LoadOrCreate(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, record{
			Version:   recordVersion,
			NodeID:    id.NodeID,
			PublicKey: base64.StdEncoding.EncodeToString(id.PublicKey),
			CreatedAt: id.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		}
	}
	mutations := map[string]func(*record){
		"bad uuid":      func(r *record) { r.NodeID = "not-a-uuid" },
		"v1 uuid":       func(r *record) { r.NodeID = "00000000-0000-1000-8000-000000000000" },
		"bad version":   func(r *record) { r.Version = 99 },
		"short pubkey":  func(r *record) { r.PublicKey = base64.StdEncoding.EncodeToString([]byte("short")) },
		"bad timestamp": func(r *record) { r.CreatedAt = "yesterday" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			dir, r := good(t)
			mutate(&r)
			writeRecord(t, dir, r)
			if _, _, err := LoadOrCreate(dir); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("want ErrCorrupt, got %v", err)
			}
		})
	}
	t.Run("not json", func(t *testing.T) {
		dir, _ := good(t)
		if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := LoadOrCreate(dir); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("want ErrCorrupt, got %v", err)
		}
	})
}

func TestLeftoverKeyFromCrashedCreateIsReplaced(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeyFile), []byte("junk from a crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, created, err := LoadOrCreate(dir)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if _, _, err := LoadOrCreate(dir); err != nil {
		t.Fatalf("reload after replacement: %v", err)
	}
	_ = id
}

func TestNoTempFilesLeftBehind(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "state")
	if _, _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != RecordFile && e.Name() != KeyFile {
			t.Errorf("unexpected file %q", e.Name())
		}
	}
}

func TestUUIDsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		if !uuidRE.MatchString(u) || seen[u] {
			t.Fatalf("bad or repeated uuid %q", u)
		}
		seen[u] = true
	}
}

func writeRecord(t *testing.T, dir string, r record) {
	t.Helper()
	raw := []byte(`{"version":` + strconv.Itoa(r.Version) + `,"node_id":"` + r.NodeID + `","public_key":"` + r.PublicKey + `","created_at":"` + r.CreatedAt + `"}`)
	if err := os.WriteFile(filepath.Join(dir, RecordFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}
