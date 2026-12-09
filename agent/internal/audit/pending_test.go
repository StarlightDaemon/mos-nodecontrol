package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pendingDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("NC_TEST_TMP")
	if base == "" {
		base = t.TempDir()
	}
	dir, err := os.MkdirTemp(base, "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// A console change made while the agent was stopped reaches the record at the
// next start, with its own time and the actor "console", and the file is gone.
func TestPendingConsoleChangesAreTakenIn(t *testing.T) {
	dir := pendingDir(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if err := AppendPending(dir, PeerAdded, pin, "invitation", at); err != nil {
		t.Fatal(err)
	}
	if err := AppendPending(dir, PeerRemoved, pin, "console", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, PendingFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", info, err)
	}
	l := New("run")
	l.Now = func() time.Time { return at.Add(time.Hour) }
	n, err := l.TakePending(dir)
	if err != nil || n != 2 {
		t.Fatalf("taken %d, %v", n, err)
	}
	got := l.Since("", 0, 0).Entries
	if len(got) != 2 || got[0].Kind != PeerAdded || got[1].Kind != PeerRemoved {
		t.Fatalf("entries: %+v", got)
	}
	if got[0].Actor != Console || got[0].Time != "2026-12-08T10:00:00Z" || got[1].Time != "2026-12-08T10:01:00Z" || got[0].Subject != pin {
		t.Fatalf("entry fields: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, PendingFile)); !os.IsNotExist(err) {
		t.Fatalf("file left behind: %v", err)
	}
	// Nothing waiting: nothing taken, no error.
	if n, err := l.TakePending(dir); n != 0 || err != nil {
		t.Fatalf("second take: %d %v", n, err)
	}
}

// Only the registry changes the console can make are accepted, and only words
// from the vocabulary: no free text, paths or other kinds, either when written
// or when a line was put into the file some other way.
func TestPendingAcceptsOnlyConsoleRegistryChanges(t *testing.T) {
	dir := pendingDir(t)
	now := time.Now()
	for _, kind := range []string{ControlsEnabled, PairingUnlocked, Task, "made-up"} {
		if err := AppendPending(dir, kind, pin, "", now); err == nil {
			t.Fatalf("%s accepted", kind)
		}
	}
	lines := strings.Join([]string{
		`{"time":"2026-12-08T10:00:00Z","kind":"controls-enabled"}`,
		`{"time":"2026-12-08T10:00:00Z","kind":"peer-added","subject":"/etc/passwd","detail":"rm -rf /; echo"}`,
		`not json`,
		`{"time":"yesterday","kind":"peer-removed"}`,
		`{"time":"2026-12-08T10:00:00Z","kind":"peer-removed","subject":"` + pin + `","detail":"console"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, PendingFile), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	l := New("run")
	n, err := l.TakePending(dir)
	if err != nil || n != 2 {
		t.Fatalf("taken %d, %v", n, err)
	}
	got := l.Since("", 0, 0).Entries
	if got[0].Kind != PeerAdded || got[0].Subject != "" || got[0].Detail != "" {
		t.Fatalf("unclean fields kept: %+v", got[0])
	}
	if got[1].Kind != PeerRemoved || got[1].Subject != pin {
		t.Fatalf("second: %+v", got[1])
	}
}

// The file is bounded; beyond the limit the command is told, the file keeps
// its size, and what is there is still taken in.
func TestPendingIsBounded(t *testing.T) {
	dir := pendingDir(t)
	now := time.Now()
	for i := 0; i < PendingLines; i++ {
		if err := AppendPending(dir, PeerRemoved, pin, "console", now); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
	}
	if err := AppendPending(dir, PeerRemoved, pin, "console", now); err != ErrPendingFull {
		t.Fatalf("over the limit: %v", err)
	}
	l := New("run")
	if n, err := l.TakePending(dir); n != PendingLines || err != nil {
		t.Fatalf("taken %d, %v", n, err)
	}
	if err := AppendPending(dir, PeerRemoved, pin, "console", now); err != nil {
		t.Fatalf("after taking: %v", err)
	}
}

// A link or a file others can read is not used.
func TestPendingRefusesLinksAndOpenFiles(t *testing.T) {
	dir := pendingDir(t)
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, PendingFile)); err != nil {
		t.Fatal(err)
	}
	if err := AppendPending(dir, PeerRemoved, pin, "console", time.Now()); err == nil {
		t.Fatal("wrote through a link")
	}
	if _, err := New("run").TakePending(dir); err == nil {
		t.Fatal("read through a link")
	}
	os.Remove(filepath.Join(dir, PendingFile))
	if err := os.WriteFile(filepath.Join(dir, PendingFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AppendPending(dir, PeerRemoved, pin, "console", time.Now()); err == nil {
		t.Fatal("wrote to a file others can read")
	}
}
