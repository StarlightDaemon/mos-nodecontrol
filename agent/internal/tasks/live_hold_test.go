package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
	"github.com/google/uuid"
)

func TestHeldLiveVMNeverExecutesAfterRestart(t *testing.T) {
	for _, finish := range []string{"release", "close", "lost-input", "commit-error"} {
		t.Run(finish, func(t *testing.T) {
			ctx := t.Context()
			cfg := vmPool(t)
			s := openLiveTasks(t, cfg)
			j := liveJob()
			held := j
			held.Revision = [32]byte{}
			if _, err := s.EnqueueLiveVM(ctx, j); err == nil {
				t.Fatal("unreserved move accepted")
			}
			if _, err := s.HoldLiveVM(ctx, j); err == nil {
				t.Fatal("held a confirmed payload")
			}
			stageLiveJob(t, s, j)
			if _, err := s.EnqueueLiveVM(ctx, held); err == nil {
				t.Fatal("queued unapproved request")
			}
			if err := s.db.Cancel(j.Task); err != ErrConflict {
				t.Fatal("cancelled without checking pending decision")
			}
			closeLiveTasks(t, s)
			s = openLiveTasks(t, cfg)
			defer closeLiveTasks(t, s)
			d, ok, err := s.FindLiveVM(ctx, held)
			if err != nil || !ok || d.State != "confirming" || d.ID != j.Task || d.Fresh {
				t.Fatal("lost pending task")
			}
			raw, err := held.encoded(true)
			vmOK(t, err)
			if _, err := liveVMInput(raw); err == nil {
				t.Fatal("held request became valid worker input")
			}
			task, err := s.HoldLiveVM(ctx, held)
			vmOK(t, err)
			if task != d {
				t.Fatal("replaced task")
			}
			if busy, err := s.Busy(); err != nil || !busy {
				t.Fatal("lost hold on maintenance")
			}
			if !errors.Is(s.db.ReserveHost(ctx, hostReceipt(), ""), hostprep.ErrBusy) {
				t.Fatal("allowed host change")
			}
			for _, peer := range []string{j.Plan.Source, j.Plan.Destination, j.Initiator} {
				rows, err := s.LinkTasks(ctx, peer)
				if err != nil || len(rows) != 1 || !rows[0].Move || rows[0].State != "confirming" {
					t.Fatal("lost affected peer")
				}
			}
			wait, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
			s.Execute = func(context.Context, Task, string, func(int, string) error) error {
				t.Fatal("worker ran an incomplete confirmation")
				return nil
			}
			s.work(wait, s.db, s.anchor)
			cancel()
			bad := held
			bad.Principal = strings.Repeat("f", 64)
			if s.AbandonLiveVM(ctx, bad, d.Updated) == nil || s.AbandonLiveVM(ctx, held, "stale") == nil {
				t.Fatal("stale cancellation")
			}
			for _, change := range []func(*LiveVM){
				func(v *LiveVM) { v.Task = uuid.NewString() },
				func(v *LiveVM) { v.Plan.Epoch++ },
				func(v *LiveVM) { v.AccessReview = strings.Repeat("1", 64) },
				func(v *LiveVM) { v.Principal = bad.Principal },
			} {
				fake := j
				change(&fake)
				if _, err := s.EnqueueLiveVM(ctx, fake); err == nil {
					t.Fatal("substituted approval")
				}
			}
			switch finish {
			case "release":
				next, err := s.EnqueueLiveVM(ctx, j)
				vmOK(t, err)
				if !next.Fresh || next.ID != d.ID || next.Created != d.Created || next.State != "queued" {
					t.Fatal("changed identity")
				}
				if s.AbandonLiveVM(ctx, held, d.Updated) == nil {
					t.Fatal("late abandonment")
				}
			case "close":
				vmOK(t, s.AbandonLiveVM(ctx, held, d.Updated))
				if _, err := s.EnqueueLiveVM(ctx, j); err == nil {
					t.Fatal("revived closed request")
				}
				if _, err := s.HoldLiveVM(ctx, held); err == nil {
					t.Fatal("reissued closed reservation")
				}
				if busy, err := s.Busy(); err != nil || busy {
					t.Fatal("closed reservation still blocks maintenance")
				}
				if prev, ok, err := s.FindLiveVM(ctx, held); err != nil || !ok || prev.State != "cancelled" {
					t.Fatal("lost cancellation")
				}
			case "lost-input":
				_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", raw+" ", j.Task)
				vmOK(t, err)
				if _, err := s.EnqueueLiveVM(ctx, j); err == nil {
					t.Fatal("repaired malformed task")
				}
				if s.AbandonLiveVM(ctx, held, d.Updated) == nil {
					t.Fatal("closed malformed task")
				}
			case "commit-error":
				_, err = s.db.db.Exec(`CREATE TRIGGER reject AFTER UPDATE ON tasks BEGIN SELECT RAISE(ABORT,'simulated error'); END`)
				vmOK(t, err)
				if _, err := s.EnqueueLiveVM(ctx, j); err == nil {
					t.Fatal("failed activation accepted")
				}
				if prev, ok, err := s.FindLiveVM(ctx, held); err != nil || !ok || prev != d {
					t.Fatal("partial approval survived rollback")
				}
			}
		})
	}
}

func TestHeldLiveVMCompetingResolutions(t *testing.T) {
	ctx := t.Context()
	s := openLiveTasks(t, vmPool(t))
	defer closeLiveTasks(t, s)
	for trial := 0; trial < 8; trial++ {
		j := liveJob()
		held := j
		held.Revision = [32]byte{}
		task, err := s.HoldLiveVM(ctx, held)
		vmOK(t, err)
		gate := make(chan struct{})
		type resolution struct {
			state string
			err   error
		}
		out := make(chan resolution, 2)
		go func() { <-gate; _, err := s.EnqueueLiveVM(ctx, j); out <- resolution{"queued", err} }()
		go func() { <-gate; out <- resolution{"cancelled", s.AbandonLiveVM(ctx, held, task.Updated)} }()
		close(gate)
		first, second := <-out, <-out
		if (first.err == nil) == (second.err == nil) {
			t.Fatal("expected exactly one decision")
		}
		if first.err != nil {
			first = second
		}
		actual, ok, err := s.FindLiveVM(ctx, held)
		if err != nil || !ok || actual.State != first.state || actual.ID != held.Task {
			t.Fatal("final state disagreed with the decision")
		}
		detail, err := s.db.Get(held.Task)
		vmOK(t, err)
		if len(detail.Events) != 2 || detail.Events[0].State != "confirming" || detail.Events[1].State != actual.State {
			t.Fatal("non-atomic history")
		}
	}
}
