package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func hostReceipt() hostprep.Receipt {
	return hostprep.Receipt{ID: uuid.NewString(), Node: uuid.NewString(), Actor: "mos-admin/operator", Operation: hostprep.Mount, Proof: strings.Repeat("1", 64), Target: strings.Repeat("2", 64), RequiredMiB: 128, State: hostprep.Reviewing}
}

func hostDB(t *testing.T) (string, *Store) {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "tasks")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return dir, db
}

func TestHostJournalSurvivesRestartInIsolation(t *testing.T) {
	ctx := context.Background()
	dir, db := hostDB(t)
	if old, err := db.LatestHost(ctx); err != nil || old != (hostprep.Receipt{}) {
		t.Fatal(old, err)
	}
	r := hostReceipt()
	if err := db.ReserveHost(ctx, r, ""); err != nil {
		t.Fatal(err)
	}
	altered := r
	altered.Target = strings.Repeat("a", 64)
	if db.AdvanceHost(ctx, altered, hostprep.Applying) == nil || db.AdvanceHost(ctx, r, hostprep.Applied) == nil {
		t.Fatal("unreviewed transition")
	}
	if err := db.AdvanceHost(ctx, r, hostprep.Applying); err != nil {
		t.Fatal(err)
	}
	if db.AdvanceHost(ctx, r, hostprep.Cancelled) == nil {
		t.Fatal("stale cancellation")
	}
	r.State = hostprep.Applying
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = reopened.recover(); err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.LatestHost(ctx); err != nil || got != r {
		t.Fatal(got, err)
	}
	if jobs, err := reopened.List(); err != nil || len(jobs) != 0 {
		t.Fatal("private operation entered the task queue")
	}
	if reopened.ReserveHost(ctx, hostReceipt(), r.ID) != hostprep.ErrBusy {
		t.Fatal("admitted second host operation")
	}
	for _, op := range []string{"move", "resume-move", "auto-move", "evacuate", "start", "restart", "prepare-lxc", "prepare-compose"} {
		if _, err := reopened.submit("console", uuid.NewString(), op, ""); !errors.Is(err, hostprep.ErrBusy) {
			t.Fatal(op, err)
		}
	}
	for _, op := range []string{"stop", "plan", "preview", "inventory-refresh"} {
		if _, err := reopened.submit("console", uuid.NewString(), op, ""); err != nil {
			t.Fatal(op, err)
		}
	}
	if err := reopened.AdvanceHost(ctx, r, hostprep.Inspect); err != nil {
		t.Fatal(err)
	}
	r.State = hostprep.Inspect
	if err := reopened.AdvanceHost(ctx, r, hostprep.Applied); err != nil {
		t.Fatal(err)
	}
	if err := reopened.ReserveHost(ctx, hostReceipt(), r.ID); err != hostprep.ErrBusy {
		t.Fatal("queued work did not exclude changes", err)
	}
	if _, err := reopened.submit("console", uuid.NewString(), "move", ""); err != nil {
		t.Fatal(err)
	}
}

func TestHostJournalCompetingWritersAndBounds(t *testing.T) {
	ctx := context.Background()
	dir, db := hostDB(t)
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, store := range []*Store{db, second} {
		wg.Add(1)
		go func() { defer wg.Done(); results <- store.ReserveHost(ctx, hostReceipt(), "") }()
	}
	wg.Wait()
	close(results)
	n := 0
	for err := range results {
		if err == nil {
			n++
		} else if !errors.Is(err, hostprep.ErrBusy) {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Fatal("admitted", n)
	}
	r, err := db.LatestHost(ctx)
	if err != nil || db.AdvanceHost(ctx, r, hostprep.Cancelled) != nil {
		t.Fatal("cannot release the unused reservation")
	}
	if db.ReserveHost(ctx, r, r.ID) == nil {
		t.Fatal("duplicate operation ID")
	}
	if second.ReserveHost(ctx, hostReceipt(), "") != hostprep.ErrBusy {
		t.Fatal("stale review survived a completed competing change")
	}
	for i := 0; i < 104; i++ {
		previous := r.ID
		r = hostReceipt()
		if db.ReserveHost(ctx, r, previous) != nil || db.AdvanceHost(ctx, r, hostprep.Cancelled) != nil {
			t.Fatal(i)
		}
	}
	if db.db.QueryRow("SELECT count(*) FROM host_changes").Scan(&n) != nil || n != 100 {
		t.Fatal(n)
	}
	if _, err := db.db.Exec("UPDATE host_changes SET target='' WHERE id=?", r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LatestHost(ctx); err != hostprep.ErrJournal {
		t.Fatal("damaged record accepted")
	}
	if err := new(Service).ReserveHost(ctx, hostReceipt(), r.ID); err != hostprep.ErrJournal {
		t.Fatal("offline store accepted a change")
	}
}
