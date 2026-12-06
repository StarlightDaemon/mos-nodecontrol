package tasks

import (
	"os"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func openPrivate(t *testing.T) *Store {
	t.Helper()
	dir := testutil.TempDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func fill(t *testing.T, s *Store, n int, at time.Time) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := tx.Exec("INSERT INTO audit(at,kind,actor,subject,detail) VALUES(?,?,?,?,?)", at.UTC().Format(time.RFC3339), audit.Task, audit.Server, uuid.NewString(), "move queued"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func rows(t *testing.T, s *Store, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM audit "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// moves runs n tasks through queued, running and succeeded: three entries
// each, all written by the task store, none through the audit logger.
func moves(t *testing.T, s *Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		task, err := s.submit("local-console", uuid.NewString(), "move", `{"operation":"move","kind":"lxc","name":"web"}`)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.change(task.ID, "queued", "running", 10, "started"); err != nil {
			t.Fatal(err)
		}
		if err := s.change(task.ID, "running", "succeeded", 100, "done"); err != nil {
			t.Fatal(err)
		}
	}
}

// A server whose activity is all tasks keeps at most audit.MaxRows entries.
func TestTaskActivityStaysWithinRowLimit(t *testing.T) {
	s := openPrivate(t)
	fill(t, s, audit.MaxRows, time.Now())
	moves(t, s, 120)
	if n := rows(t, s, ""); n > audit.MaxRows {
		t.Fatalf("%d activity entries kept, limit %d", n, audit.MaxRows)
	}
}

// Entries older than audit.MaxAge go even when nothing but tasks is written.
func TestTaskActivityStaysWithinAgeLimit(t *testing.T) {
	s := openPrivate(t)
	fill(t, s, 50, time.Now().Add(-audit.MaxAge-24*time.Hour))
	moves(t, s, 2)
	cutoff := time.Now().Add(-audit.MaxAge).UTC().Format(time.RFC3339)
	if n := rows(t, s, "WHERE at<?", cutoff); n != 0 {
		t.Fatalf("%d entries older than %v kept", n, audit.MaxAge)
	}
	if n := rows(t, s, ""); n != 6 {
		t.Fatalf("new task entries lost: %d", n)
	}
}
