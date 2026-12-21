package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func TestJournalRecoveryAndIdempotency(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	request := uuid.NewString()
	task, err := db.Submit("console", request, "inventory-refresh")
	if err != nil {
		t.Fatal(err)
	}
	// Only the request that created the task is marked as new; the same
	// request sent again while the task still waits is not.
	if again, err := db.Submit("console", request, "inventory-refresh"); err != nil || !task.Fresh || again.Fresh || again.State != "queued" || again.Created != again.Updated {
		t.Fatalf("new-task mark: first %+v again %+v %v", task, again, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dup, err := db.Submit("console", request, "inventory-refresh")
			if err != nil || dup.ID != task.ID {
				t.Errorf("idempotency: %v %+v", err, dup)
			}
		}()
	}
	wg.Wait()
	if err := db.change(task.ID, "queued", "running", 10, "read started"); err != nil {
		t.Fatal(err)
	}
	if db.Cancel(task.ID) == nil {
		t.Fatal("cancelled running work")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.recover(); err != nil {
		t.Fatal(err)
	}
	if err := db.Cancel(task.ID); err != nil {
		t.Fatal(err)
	}
	d, err := db.Get(task.ID)
	if err != nil || d.State != "cancelled" || len(d.Events) != 4 {
		t.Fatalf("history %+v, %v", d, err)
	}
	list, err := db.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("tasks %v, %v", list, err)
	}
}

func TestPoolTaskService(t *testing.T) {
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.PoolsRoot = dir
	cfg.LogPool = "tank"
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	pool := cfg.PoolMountPath()
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, cfg.MountInfoPath, "")
	s := NewService(cfg, func(ctx context.Context) (string, error) { return "inventory recorded", nil })
	if _, _, err := s.openPool(); err == nil {
		t.Fatal("used unmounted directory")
	}
	if _, err := os.Stat(filepath.Join(pool, ".mos-nodecontrol")); !os.IsNotExist(err) {
		t.Fatal("wrote under missing mount")
	}
	f, err := os.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	var mount string
	for _, line := range strings.Split(string(info), "\n") {
		if strings.HasPrefix(line, "mnt_id:") {
			mount = strings.Fields(line)[1]
		}
	}
	testutil.WriteFile(t, cfg.MountInfoPath, fmt.Sprintf("%s 1 1:1 / %s rw - ext4 pool rw\n", mount, pool))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	mux := http.NewServeMux()
	s.Register(mux)
	key := uuid.NewString()
	call := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	deadline := time.Now().Add(5 * time.Second)
	var submitted Task
	for time.Now().Before(deadline) {
		w := call("POST", "/tasks/inventory")
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &submitted); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if submitted.ID == "" {
		t.Fatal("task not accepted")
	}
	for time.Now().Before(deadline) {
		w := call("GET", "/tasks/"+submitted.ID)
		var d Detail
		if json.Unmarshal(w.Body.Bytes(), &d) == nil && d.State == "succeeded" {
			if len(d.Events) != 3 || d.Progress != 100 {
				t.Fatalf("task: %+v", d)
			}
			testutil.WriteFile(t, cfg.MountInfoPath, "")
			if w := call("GET", "/tasks"); w.Code != http.StatusServiceUnavailable {
				t.Fatal("used detached pool")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("task did not finish")
}

// A move names its workload by the ID of its move record. The list and the
// detail carry that ID, so the page can tell a failed move that waits for
// Resume from a plain failure (OL-085, D-092). Anything not shaped like an ID
// is left out, and the activity entry does not change.
func TestWorkloadIDNamed(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	const dest = "22222222-2222-4222-8222-222222222222"
	for _, c := range []struct{ payload, workload, destination, workloadID string }{
		{`{"operation":"move","workload":"` + id + `","destination":"` + dest + `"}`, "", dest, id},
		{`{"operation":"auto-move","kind":"lxc","name":"web","destination":"` + dest + `"}`, "lxc/web", dest, ""},
		{`{"operation":"move","workload":"00000000-0000-4000-8000-00000000000A"}`, "", "", ""},
		{`{"operation":"move","workload":"../etc"}`, "", "", ""},
		{`{"operation":"move","workload":7}`, "", "", ""},
		{``, "", "", ""},
	} {
		w, d, i, transaction := named(c.payload)
		if w != c.workload || d != c.destination || i != c.workloadID || transaction != "" {
			t.Errorf("named(%s) = %q %q %q", c.payload, w, d, i)
		}
	}
	for _, tc := range []struct{ op, transaction, want string }{
		{"resume-move", id, id}, {"resume-move", "old", ""}, {"remove-retained", id, ""}, {"move", id, ""},
	} {
		_, _, _, got := named(`{"operation":"` + tc.op + `","transaction":"` + tc.transaction + `"}`)
		if got != tc.want {
			t.Errorf("%s exposed transaction %q, want %q", tc.op, got, tc.want)
		}
	}
	dir := filepath.Join(testutil.TempDir(t), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	move, err := s.submit("administrator-session", uuid.NewString(), "move", `{"operation":"move","workload":"`+id+`","destination":"`+dest+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.change(move.ID, "queued", "running", 10, "worker started"); err != nil {
		t.Fatal(err)
	}
	if err := s.change(move.ID, "running", "failed", 100, "the move stopped"); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].WorkloadID != id || list[0].Destination != dest || list[0].State != "failed" {
		t.Fatalf("list: %+v %v", list, err)
	}
	raw, _ := json.Marshal(list[0])
	if !strings.Contains(string(raw), `"workload_id":"`+id+`"`) {
		t.Fatalf("the list sends the ID as workload_id: %s", raw)
	}
	if d, err := s.Get(move.ID); err != nil || d.WorkloadID != id || d.State != "failed" {
		t.Fatalf("detail: %+v %v", d.Task, err)
	}
	// A task without one does not send the field at all (an older page sees nothing new).
	refresh, err := s.Submit("local-console", uuid.NewString(), "inventory-refresh")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(refresh)
	if strings.Contains(string(raw), "workload_id") {
		t.Fatalf("an empty ID is left out: %s", raw)
	}
	entries, _ := s.AuditSince(0, 100)
	for _, e := range entries {
		if e.Subject == move.ID && strings.Contains(e.Detail, id) {
			t.Fatalf("the activity entry names the ID: %+v", e)
		}
	}
}
