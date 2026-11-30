// Package testutil provides helpers for tests that need real directories.
//
// Tests must not use the system temp directory by default: they create their
// directories under NC_TEST_TMP (the Makefile sets it to a folder inside the
// working tree) and keep paths short, because Unix socket paths are limited to
// about 108 bytes.
package testutil

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// maxSocketPath is a safe margin under the kernel's sun_path limit.
const maxSocketPath = 100

// TempDir returns a fresh, short-named directory removed when the test ends.
func TempDir(t testing.TB) string {
	t.Helper()
	base := os.Getenv("NC_TEST_TMP")
	if base == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, hex.EncodeToString(b[:]))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// RunDir returns a short run directory inside a fresh temp dir and checks
// that a socket in it would fit the kernel's path limit.
func RunDir(t testing.TB) string {
	t.Helper()
	run := filepath.Join(TempDir(t), "r")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if n := len(filepath.Join(run, "agent.sock")); n > maxSocketPath {
		t.Fatalf("socket path would be %d bytes (limit ~%d): set NC_TEST_TMP to a shorter directory", n, maxSocketPath)
	}
	return run
}

// WriteFile writes content to path, creating parent directories.
func WriteFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
