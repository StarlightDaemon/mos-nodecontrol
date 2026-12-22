package tasks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func TestLinkTasksIncludeActiveWorkOutsideHistory(t *testing.T) {
	dir := filepath.Join(testutil.TempDir(t), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	peer, other, profile := uuid.NewString(), uuid.NewString(), uuid.NewString()
	add := func(actor, op, payload string) Task {
		t.Helper()
		task, e := s.submit(actor, uuid.NewString(), op, payload)
		if e != nil {
			t.Fatal(e)
		}
		return task
	}
	moving := add("admin", "auto-move", `{"kind":"lxc","name":"guest","workload":"`+profile+`","destination":"`+peer+`","data":"/private/folder"}`)
	if err := s.change(moving.ID, "queued", "running", 10, "begin"); err != nil {
		t.Fatal(err)
	}
	from := add(peer, "restart", `{"kind":"compose","name":"service","requested_by":"private-admin"}`)
	ended := add(peer, "stop", `{"kind":"compose","name":"stale"}`)
	if err := s.Cancel(ended.ID); err != nil {
		t.Fatal(err)
	}
	for range 101 {
		add(other, "move", `{"destination":"`+other+`"}`)
	}
	out, err := s.linkTasks(context.Background(), peer)
	if err != nil || len(out) != 2 || out[0].ID != moving.ID || !out[0].Move || out[0].State != "running" || out[0].Profile != profile ||
		out[0].Workload != "lxc/guest" || out[1].ID != from.ID || out[1].Move || out[1].State != "queued" {
		t.Fatalf("active tasks %+v %v", out, err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), peer) {
		t.Fatal("private task detail returned")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.linkTasks(ctx, peer); err == nil {
		t.Fatal("timed out task check presented as complete")
	}
	add(peer, "restart", "{")
	if _, err = s.linkTasks(context.Background(), peer); err == nil {
		t.Fatal("corrupt task input hidden")
	}
	if _, err = (*Service)(nil).LinkTasks(context.Background(), peer); err == nil {
		t.Fatal("unavailable pool presented as idle")
	}
}
