package tasks

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// The activity record shares the task database: entries survive reopening,
// are bounded by age and by count, and task changes are written without the
// free text of the task journal.
func TestAuditTableBoundsAndTaskEntries(t *testing.T) {
	dir := testutil.TempDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	stamp := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	for i := 0; i < 30; i++ {
		age := time.Duration(30-i) * time.Hour
		if err := s.AppendAudit(audit.Entry{Time: stamp(age), Kind: audit.PairingLocked, Actor: audit.Administrator}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.AuditSince(0, 100)
	if err != nil || len(all) != 30 || all[0].Seq != 1 || all[29].Seq != 30 {
		t.Fatalf("since: %d %v", len(all), err)
	}
	if tail, _ := s.AuditTail(5); len(tail) != 5 || tail[0].Seq != 26 || tail[4].Seq != 30 {
		t.Fatalf("tail: %+v", tail)
	}
	if rest, _ := s.AuditSince(28, 100); len(rest) != 2 {
		t.Fatalf("after 28: %+v", rest)
	}
	// By age: everything older than ten hours goes.
	if err := s.PruneAudit(now.Add(-10*time.Hour-time.Minute), 1000); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.AuditSince(0, 100); len(left) != 10 || left[0].Seq != 21 {
		t.Fatalf("pruned by age: %d from %d", len(left), left[0].Seq)
	}
	// By count: only the newest four stay.
	if err := s.PruneAudit(now.Add(-1000*time.Hour), 4); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.AuditSince(0, 100); len(left) != 4 || left[0].Seq != 27 {
		t.Fatalf("pruned by count: %+v", left)
	}
	// Sequence numbers are never reused, so a reader's cursor stays valid.
	if err := s.AppendAudit(audit.Entry{Time: stamp(0), Kind: audit.PairingUnlocked, Actor: audit.Administrator}); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.AuditSince(30, 100); len(left) != 1 || left[0].Seq != 31 {
		t.Fatalf("after prune: %+v", left)
	}

	// A move: queued, running, failed. Three entries, with the workload
	// reference and no journal text. An inventory refresh leaves none.
	move, err := s.submit("administrator-session", uuid.NewString(), "move", `{"operation":"move","kind":"lxc","name":"web","destination":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.change(move.ID, "queued", "running", 10, "worker started"); err != nil {
		t.Fatal(err)
	}
	if err := s.change(move.ID, "running", "running", 50, "copying /mnt/tank/secret/path"); err != nil {
		t.Fatal(err)
	}
	if err := s.change(move.ID, "running", "failed", 100, "rsync: /mnt/tank/secret/path: No space left"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit("local-console", uuid.NewString(), "inventory-refresh"); err != nil {
		t.Fatal(err)
	}
	odd, err := s.submit("local-console", uuid.NewString(), "stop", `{"operation":"stop","kind":"docker","name":"we<b>ird name"}`)
	if err != nil {
		t.Fatal(err)
	}
	// An automatic move names its destination too (OL-065).
	dest := "22222222-2222-4222-8222-222222222222"
	auto, err := s.submit("administrator-session", uuid.NewString(), "auto-move", `{"operation":"auto-move","kind":"compose","name":"app","destination":"`+dest+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	// A linked server submits under its node ID: the entry says a linked
	// server asked, not an administrator of this server (OL-084).
	asked, err := s.submit(dest, uuid.NewString(), "restart", `{"operation":"restart","kind":"docker","name":"web"}`)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range list {
		switch task.ID {
		case auto.ID:
			if task.Workload != "compose/app" || task.Destination != dest {
				t.Fatalf("auto-move in the list: %+v", task)
			}
		case move.ID:
			if task.Workload != "lxc/web" || task.Destination != "" {
				t.Fatalf("a destination that is not a server ID is not shown: %+v", task)
			}
		case odd.ID:
			if task.Workload != "" {
				t.Fatalf("an unusual name is not shown: %+v", task)
			}
		}
	}
	if d, err := s.Get(auto.ID); err != nil || d.Workload != "compose/app" || d.Destination != dest {
		t.Fatalf("detail: %+v %v", d.Task, err)
	}
	entries, _ := s.AuditSince(31, 100)
	var got []string
	for _, e := range entries {
		if e.Kind != audit.Task || strings.Contains(e.Detail, "/mnt") || strings.Contains(e.Detail, "rsync") {
			t.Fatalf("entry: %+v", e)
		}
		got = append(got, e.Actor+" "+e.Subject+" "+e.Detail)
	}
	want := []string{
		"administrator " + move.ID + " move lxc/web queued",
		"server " + move.ID + " move lxc/web running",
		"server " + move.ID + " move lxc/web failed",
		"console " + odd.ID + " stop queued",
		"administrator " + auto.ID + " auto-move compose/app " + dest + " queued",
		"peer " + asked.ID + " restart docker/web queued",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("task entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopening keeps the record, and the schema version an older agent
	// checks is unchanged.
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("schema version %d %v", version, err)
	}
	if kept, _ := s.AuditTail(100); len(kept) != 11 {
		t.Fatalf("after reopen: %d", len(kept))
	}
}
