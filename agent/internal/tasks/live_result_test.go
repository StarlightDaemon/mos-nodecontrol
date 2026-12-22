package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

func TestLiveVMResultRequiresOneVerifiedWorker(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, mode := range []string{"cancelled", "complete", "empty", "error-after", "locked", "lost-result", "preflight-after", "foreign", "changed-input"} {
			t.Run(fmt.Sprintf("%t/%s", restart, mode), func(t *testing.T) {
				cfg := vmPool(t)
				s := openLiveTasks(t, cfg)
				j := liveJob()
				stageLiveJob(t, s, j)
				task, err := s.EnqueueLiveVM(t.Context(), j)
				vmOK(t, err)
				wantOp := MoveLiveVM
				if restart {
					vmOK(t, s.db.change(task.ID, "queued", "running", 10, "worker started"))
					closeLiveTasks(t, s)
					s = openLiveTasks(t, cfg)
					wantOp = ReconcileLiveVM
					if s.db.Cancel(j.Task) == nil {
						t.Fatal("cancelled queued recovery")
					}
				}
				defer func() { closeLiveTasks(t, s) }()
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				calls := 0
				enabled := true
				s.CanExecute = func() bool { return enabled }
				var old context.Context
				var job Task
				var input string
				s.Execute = func(worker context.Context, ticket Task, raw string, p func(int, string) error) error {
					calls++
					old, job, input = context.WithoutCancel(worker), ticket, raw
					if ticket.Operation != wantOp || ticket.ID != j.Task {
						t.Fatal("wrong dispatch")
					}
					if s.db.Cancel(j.Task) == nil || s.db.change(j.Task, "running", "cancelled", 100, "cancelled") == nil ||
						s.db.change(j.Task, "running", "succeeded", 100, "done") == nil {
						t.Fatal("generic completion")
					}
					if s.RecordLiveResult(worker, ticket, raw, vmguard.LiveInspection{}, func(context.Context, migration.LiveRecovery) error {
						t.Fatal("inspected without a valid decision")
						return nil
					}) == nil {
						t.Fatal("empty inspection")
					}
					if mode == "empty" {
						return nil
					}
					if mode == "foreign" {
						ticket.ID = j.Request
						if s.recordLiveResult(worker, ticket, raw, true) == nil {
							t.Fatal("foreign task")
						}
						return nil
					}
					vmOK(t, p(90, "private text"))
					vmOK(t, s.recordLiveResult(worker, ticket, raw, mode != "complete"))
					if s.recordLiveResult(worker, ticket, raw, mode == "complete") == nil {
						t.Fatal("overwrote first result")
					}
					switch mode {
					case "error-after":
						return errors.New("private error")
					case "locked":
						enabled = false
					case "lost-result":
						cancel()
					case "preflight-after":
						return ErrLiveVMNotStarted
					case "changed-input":
						_, err := s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", raw+" ", j.Task)
						vmOK(t, err)
					}
					return nil
				}
				notice := ""
				s.Notify = func(_ context.Context, id, op, state string) {
					if id != j.Task || op != wantOp {
						t.Fatal("notification for wrong task")
					}
					notice = state
					cancel()
				}
				s.work(ctx, s.db, s.anchor)
				enabled = true
				if calls != 1 || s.recordLiveResult(old, job, input, true) == nil {
					t.Fatal("stale worker")
				}
				if mode == "lost-result" {
					if notice != "" {
						t.Fatal("published an unsaved result")
					}
					closeLiveTasks(t, s)
					s = openLiveTasks(t, cfg)
					d, err := s.db.Get(j.Task)
					vmOK(t, err)
					if d.Operation != ReconcileLiveVM || d.State != "queued" || s.db.Cancel(j.Task) == nil {
						t.Fatal("restart did not protect unknown result")
					}
					return
				}
				d, err := s.db.Get(j.Task)
				vmOK(t, err)
				want := "interrupted"
				switch mode {
				case "complete":
					want = "succeeded"
				case "cancelled":
					want = "cancelled"
				default:
					wantOp = ReconcileLiveVM
				}
				if d.State != want || notice != want || d.Operation != wantOp {
					t.Fatal("unexpected result", d.State, notice, d.Operation)
				}
				if busy, err := s.Busy(); err != nil || busy != (want == "interrupted") {
					t.Fatal("maintenance exclusion", busy, err)
				}
				body, err := json.Marshal(d)
				vmOK(t, err)
				if strings.Contains(string(body), "private") || strings.Contains(string(body), j.Principal) {
					t.Fatal("worker details escaped")
				}
				if want != "interrupted" {
					match := j
					match.Revision = [32]byte{}
					got, ok, err := s.FindLiveVM(t.Context(), match)
					if err != nil || !ok || got.State != want || s.RetryLiveVM(t.Context(), match, d.Updated) == nil {
						t.Fatal("lost settled task", err)
					}
				}
			})
		}
	}
}

func TestLiveVMResultWriteMatchesOriginalInput(t *testing.T) {
	s := openLiveTasks(t, vmPool(t))
	defer closeLiveTasks(t, s)
	j := liveJob()
	stageLiveJob(t, s, j)
	task, err := s.EnqueueLiveVM(t.Context(), j)
	vmOK(t, err)
	raw, err := j.payload()
	vmOK(t, err)
	vmOK(t, s.db.change(j.Task, "queued", "running", 10, "started"))
	task.State = "running"
	result := liveResult{task, raw, true}
	body, err := json.Marshal(result)
	vmOK(t, err)
	if string(body) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", result, result), j.Principal) {
		t.Fatal("worker result leaked")
	}
	apply := func(r liveResult) error {
		return s.db.changeWithResult(j.Task, "running", "cancelled", 100, "verified local cancellation", &r)
	}
	start, err := s.db.Get(j.Task)
	vmOK(t, err)
	for i, change := range []func(*liveResult){
		func(r *liveResult) { r.task.ID = j.Request },
		func(r *liveResult) { r.task.Actor = j.Node },
		func(r *liveResult) { r.task.RequestID = j.Task },
		func(r *liveResult) { r.task.Created += "0" },
		func(r *liveResult) { r.task.Operation = ReconcileLiveVM },
		func(r *liveResult) { r.task.State = "queued" },
		func(r *liveResult) { r.cancelled = false },
		func(r *liveResult) { r.input += " " },
	} {
		bad := result
		change(&bad)
		if err := apply(bad); err != ErrConflict {
			t.Fatalf("changed result %d returned %v", i, err)
		}
	}
	_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", raw+" ", j.Task)
	vmOK(t, err)
	if apply(result) != ErrConflict {
		t.Fatal("settled replacement task")
	}
	d, err := s.db.Get(j.Task)
	vmOK(t, err)
	if d.State != "running" || len(d.Events) != len(start.Events) {
		t.Fatal("partial transition")
	}
	_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", raw, j.Task)
	vmOK(t, err)
	vmOK(t, apply(result))
	if apply(result) != ErrConflict {
		t.Fatal("applied a result twice")
	}
	d, err = s.db.Get(j.Task)
	vmOK(t, err)
	if d.State != "cancelled" || len(d.Events) != len(start.Events)+1 {
		t.Fatal("incomplete local journal")
	}
}
