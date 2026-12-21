package testutil

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestShortDirDoesNotClaimAnExistingDirectory(t *testing.T) {
	base := TempDir(t)
	other := filepath.Join(base, "000000", "mine")
	WriteFile(t, other, "keep")
	got, err := shortDir(base, bytes.NewReader([]byte{0, 0, 0, 1, 2, 3}))
	if err != nil || got != filepath.Join(base, "010203") {
		t.Fatalf("collision retry: %q, %v", got, err)
	}
	if got, err := shortDir(base, bytes.NewReader(make([]byte, 24))); got != "" || !errors.Is(err, os.ErrExist) {
		t.Fatalf("bounded attempts: %q, %v", got, err)
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "keep" {
		t.Fatal("another test's working directory changed")
	}
}
