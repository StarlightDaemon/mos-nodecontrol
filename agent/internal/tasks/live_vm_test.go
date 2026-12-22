package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func liveJob() LiveVM {
	p := migration.LivePlan{Transaction: uuid.NewString(), Workload: uuid.NewString(), Source: uuid.NewString(), Destination: uuid.NewString(), Epoch: 2, Review: [32]byte{1}, Layout: [32]byte{2}, Bytes: 4096}
	return LiveVM{Task: uuid.NewString(), Node: p.Source, Request: uuid.NewString(), Initiator: uuid.NewString(), Principal: strings.Repeat("b", 64), AccessReview: strings.Repeat("c", 64), Plan: p, Revision: [32]byte{7}}
}

func openLiveTasks(t *testing.T, cfg *config.Config) *Service {
	t.Helper()
	s := NewService(cfg, nil)
	var err error
	s.db, s.anchor, err = s.openPool()
	vmOK(t, err)
	vmOK(t, s.db.recover())
	return s
}

func closeLiveTasks(t *testing.T, s *Service) {
	t.Helper()
	vmOK(t, s.db.Close())
	s.anchor.Close()
}

func stageLiveJob(t *testing.T, s *Service, j LiveVM) {
	t.Helper()
	j.Revision = [32]byte{}
	task, err := s.HoldLiveVM(t.Context(), j)
	vmOK(t, err)
	if task.State != "confirming" || !task.Fresh || task.ID != j.Task {
		t.Fatal("missing reservation")
	}
}

func TestLiveVMTaskPrivateAndCanonical(t *testing.T) {
	j := liveJob()
	raw, err := j.payload()
	vmOK(t, err)
	if got, err := liveVMInput(raw); err != nil || got != j {
		t.Fatal("private round trip")
	}
	if _, err := stoppedInput(raw); err == nil {
		t.Fatal("accepted as stopped")
	}
	if _, err := j.Proposal().Digest(); err != nil {
		t.Fatal("invalid proposal")
	}
	for _, malformed := range []string{raw + " ", raw[:len(raw)-1], strings.Replace(raw, "{", `{"Version":1,`, 1), strings.Replace(raw, "{", `{"Private":"unexpected",`, 1), strings.Replace(raw, MoveLiveVM, ReconcileLiveVM, 1), strings.Replace(raw, MoveLiveVM, MoveStoppedVM, 1)} {
		if _, err := liveVMInput(malformed); err == nil {
			t.Fatal("accepted ambiguous live input")
		}
	}
	body, err := json.Marshal(j)
	vmOK(t, err)
	if string(body) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", j, j), j.Principal) {
		t.Fatal("private VM task leaked")
	}
	for _, edit := range []func(*LiveVM){
		func(j *LiveVM) { j.Task = uuid.Nil.String() },
		func(j *LiveVM) { j.Task = j.Request },
		func(j *LiveVM) { j.Node = j.Initiator },
		func(j *LiveVM) { j.Principal = "administrator" },
		func(j *LiveVM) { j.Plan.Review = [32]byte{} },
		func(j *LiveVM) { j.Plan.SourceEncrypted = true },
		func(j *LiveVM) { j.Plan.Layout = [32]byte{} },
		func(j *LiveVM) { j.Plan.Epoch = 1 },
		func(j *LiveVM) { j.Revision = [32]byte{} },
		func(j *LiveVM) { j.AccessReview = "" },
		func(j *LiveVM) { j.Initiator = j.Node },
	} {
		bad := j
		edit(&bad)
		if _, err := bad.payload(); err == nil {
			t.Fatal("invalid live task")
		}
	}
	var absent *Service
	for _, op := range []string{MoveLiveVM, ReconcileLiveVM} {
		if _, err := absent.Enqueue(j.actor(), j.Request, op, raw); err != ErrLiveVM {
			t.Fatal("generic queue accepted live VM job")
		}
	}
	if _, err := absent.EnqueueLiveVM(t.Context(), j); err != ErrLiveVM {
		t.Fatal("no task pool")
	}
}

func TestLiveVMTaskExactSubmissionAndLinks(t *testing.T) {
	for _, who := range []string{"source", "destination", "controller"} {
		t.Run(who, func(t *testing.T) {
			j := liveJob()
			switch who {
			case "source":
				j.Initiator = j.Node
				j.AccessReview = ""
			case "destination":
				j.Initiator = j.Plan.Destination
			case "controller":
				j.Node = j.Plan.Destination
			}
			s := openLiveTasks(t, vmPool(t))
			defer closeLiveTasks(t, s)
			ctx := t.Context()
			stageLiveJob(t, s, j)
			task, err := s.EnqueueLiveVM(ctx, j)
			vmOK(t, err)
			if !task.Fresh || task.ID != j.Task || task.Operation != MoveLiveVM {
				t.Fatal("wrong allocation")
			}
			again, err := s.EnqueueLiveVM(ctx, j)
			if err != nil || again.Fresh || again.ID != task.ID {
				t.Fatal("duplicate live task")
			}
			lookup := j
			lookup.Revision = [32]byte{}
			lookup.Task = ""
			if found, ok, err := s.FindLiveVM(ctx, lookup); err != nil || !ok || found.ID != task.ID {
				t.Fatal("lost exact submission")
			}
			lookup.Principal = strings.Repeat("d", 64)
			if _, _, err := s.FindLiveVM(ctx, lookup); err != ErrConflict {
				t.Fatal("cross-principal match")
			}
			for _, field := range []string{"different task", "revision", "destination"} {
				changed := j
				switch field {
				case "different task":
					changed.Task = uuid.NewString()
				case "revision":
					changed.Revision[0]++
				case "destination":
					changed.Plan.Bytes += 512
				}
				if _, err := s.EnqueueLiveVM(ctx, changed); err != ErrConflict {
					t.Fatal("replaced approved input")
				}
			}
			for _, peer := range []string{j.Plan.Source, j.Plan.Destination, j.Initiator} {
				rows, err := s.LinkTasks(ctx, peer)
				vmOK(t, err)
				if len(rows) != 1 || rows[0].ID != task.ID || !rows[0].Move {
					t.Fatal("missing move during peer removal")
				}
			}
			if rows, err := s.LinkTasks(ctx, uuid.NewString()); err != nil || len(rows) != 0 {
				t.Fatal("unrelated peer blocked")
			}
			detail, err := s.db.Get(j.Task)
			vmOK(t, err)
			if detail.Destination != j.Plan.Destination || detail.WorkloadID != j.Plan.Workload || detail.Transaction != j.Plan.Transaction {
				t.Fatal("missing public status")
			}
			body, err := json.Marshal(detail)
			vmOK(t, err)
			if strings.Contains(string(body), j.Principal) || strings.Contains(string(body), "Revision") || strings.Contains(string(body), "Layout") {
				t.Fatal("private job data in status")
			}
			_, err = s.db.db.Exec("UPDATE tasks SET request_id=? WHERE id=?", uuid.NewString(), j.Task)
			vmOK(t, err)
			if _, err := s.LinkTasks(ctx, j.Plan.Source); err == nil {
				t.Fatal("unreliable removal preview")
			}
		})
	}
}

func TestLiveVMTaskInterruptedNeverRedispatches(t *testing.T) {
	j := liveJob()
	cfg := vmPool(t)
	s := openLiveTasks(t, cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	stageLiveJob(t, s, j)
	task, err := s.EnqueueLiveVM(ctx, j)
	vmOK(t, err)
	raw, err := j.payload()
	vmOK(t, err)
	never := func(worker context.Context, task Task) {
		t.Helper()
		if _, err := s.RunningLiveVM(worker, task, raw); err == nil {
			t.Fatal("stale invocation")
		}
	}
	var prior context.Context
	for attempt := 0; attempt < 3; attempt++ {
		task, err = s.EnqueueLiveVM(ctx, j)
		vmOK(t, err)
		if task.ID != j.Task || task.Fresh || task.State != "queued" || (task.Operation == MoveLiveVM) != (attempt == 0) {
			t.Fatal("interrupted copy became a fresh move")
		}
		if attempt > 0 {
			if err := s.db.Cancel(task.ID); !errors.Is(err, ErrConflict) {
				t.Fatal("cancelled a reconciliation")
			}
			if rows, err := s.LinkTasks(ctx, j.Plan.Destination); err != nil || len(rows) != 1 || !rows[0].Move {
				t.Fatal("recovery lost destination")
			}
		}
		task.State = "running"
		never(ctx, task)
		vmOK(t, s.db.change(task.ID, "queued", "running", 10, "worker started"))
		if prior != nil {
			never(prior, task)
		}
		worker, stop := vmContext(ctx, s.db, task.ID)
		if got, err := s.RunningLiveVM(worker, task, raw); err != nil || got != j {
			t.Fatal("approved worker rejected", err)
		}
		changed := task
		if attempt > 0 {
			changed.Operation = MoveLiveVM
		} else {
			changed.Operation = ReconcileLiveVM
		}
		never(worker, changed)
		other := j
		other.Revision[1]++
		payload, err := other.payload()
		vmOK(t, err)
		if _, err := s.RunningLiveVM(worker, task, payload); err == nil {
			t.Fatal("changed decision")
		}
		stop()
		prior = context.WithoutCancel(worker)
		never(prior, task)
		closeLiveTasks(t, s)
		s = openLiveTasks(t, cfg)
	}
	defer closeLiveTasks(t, s)
	s.Execute = func(worker context.Context, task Task, payload string, progress func(int, string) error) error {
		if task.Operation != ReconcileLiveVM {
			t.Fatal("native redispatch")
		}
		if got, err := s.RunningLiveVM(worker, task, payload); err != nil || got != j {
			t.Fatal("wrong task callback")
		}
		vmOK(t, progress(60, "private progress marker"))
		prior = context.WithoutCancel(worker)
		return errors.New("private error marker")
	}
	s.Notify = func(context.Context, string, string, string) { cancel() }
	s.work(ctx, s.db, s.anchor)
	detail, err := s.db.Get(j.Task)
	vmOK(t, err)
	if detail.State != "interrupted" || detail.Operation != ReconcileLiveVM {
		t.Fatal("recovery worker status")
	}
	if busy, err := s.Busy(); err != nil || !busy {
		t.Fatal("allowed maintenance during unresolved handover")
	}
	if err := s.db.ReserveHost(t.Context(), hostReceipt(), ""); err != hostprep.ErrBusy {
		t.Fatal("allowed host change during unresolved handover", err)
	}
	for _, peer := range []string{j.Plan.Source, j.Plan.Destination, j.Initiator} {
		if rows, err := s.LinkTasks(t.Context(), peer); err != nil || len(rows) != 1 || rows[0].State != "interrupted" {
			t.Fatal("forgot ownership check")
		}
	}
	body, err := json.Marshal(detail)
	vmOK(t, err)
	if strings.Contains(string(body), "private ") {
		t.Fatal("worker leaked internal details")
	}
	never(prior, task)
	testutil.WriteFile(t, cfg.MountInfoPath, "")
	if _, err := s.EnqueueLiveVM(t.Context(), j); err == nil {
		t.Fatal("detached queue")
	}
}

func TestLiveVMTaskLockChangeAndWorkerScope(t *testing.T) {
	cfg := vmPool(t)
	s := openLiveTasks(t, cfg)
	defer closeLiveTasks(t, s)
	j := liveJob()
	stageLiveJob(t, s, j)
	_, err := s.EnqueueLiveVM(t.Context(), j)
	vmOK(t, err)
	wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	calls := 0
	s.CanExecute = func() bool {
		calls++
		if calls == 1 {
			return true
		}
		stop()
		return false
	}
	s.Execute = func(context.Context, Task, string, func(int, string) error) error {
		t.Fatal("worker started while locked")
		return nil
	}
	s.work(wait, s.db, s.anchor)
	queued, err := s.db.Get(j.Task)
	vmOK(t, err)
	if queued.State != "queued" || calls < 2 {
		t.Fatal("lost waiting request")
	}
	enabled := true
	s.CanExecute = func() bool { return enabled }
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var hold func(int, string) error
	s.Execute = func(worker context.Context, task Task, payload string, progress func(int, string) error) error {
		if task.Operation != MoveLiveVM {
			t.Fatal("wrong first operation")
		}
		if got, err := s.RunningLiveVM(worker, task, payload); err != nil || got != j {
			t.Fatal("missing first worker")
		}
		if progress(100, "premature success") == nil || progress(-1, "invalid") == nil {
			t.Fatal("invalid progress accepted")
		}
		vmOK(t, progress(22, "local runtime identifier"))
		hold = progress
		enabled = false
		if _, err := s.RunningLiveVM(worker, task, payload); err == nil || progress(80, "stale") == nil {
			t.Fatal("worker survived lock")
		}
		return ErrLiveVM
	}
	s.Notify = func(context.Context, string, string, string) { cancel() }
	s.work(ctx, s.db, s.anchor)
	enabled = true
	if hold == nil || hold(80, "late") == nil {
		t.Fatal("worker escaped its lifetime")
	}
	detail, err := s.db.Get(j.Task)
	vmOK(t, err)
	if detail.State != "interrupted" || detail.Operation != ReconcileLiveVM {
		t.Fatal("lost worker was successful")
	}
	for _, e := range detail.Events {
		if strings.Contains(e.Detail, "runtime identifier") {
			t.Fatal("leaked worker message")
		}
	}
}

func TestLiveVMTaskRejectsReplacedInput(t *testing.T) {
	s := openLiveTasks(t, vmPool(t))
	defer closeLiveTasks(t, s)
	j := liveJob()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stageLiveJob(t, s, j)
	_, err := s.EnqueueLiveVM(ctx, j)
	vmOK(t, err)
	_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", `{"operation":"move-live-vm","private":"test marker"}`, j.Task)
	vmOK(t, err)
	if _, err := s.LinkTasks(ctx, j.Plan.Destination); err == nil {
		t.Fatal("unverified link removal")
	}
	s.Execute = func(context.Context, Task, string, func(int, string) error) error {
		t.Fatal("dispatched damaged task input")
		return nil
	}
	s.Notify = func(context.Context, string, string, string) { cancel() }
	s.work(ctx, s.db, s.anchor)
	detail, err := s.db.Get(j.Task)
	vmOK(t, err)
	body, err := json.Marshal(detail)
	vmOK(t, err)
	if detail.State != "failed" || strings.Contains(string(body), "test marker") {
		t.Fatal("unexpected failure detail")
	}
}

func TestLiveVMTaskExplicitReconciliation(t *testing.T) {
	cfg := vmPool(t)
	s := openLiveTasks(t, cfg)
	j := liveJob()
	stageLiveJob(t, s, j)
	task, err := s.EnqueueLiveVM(t.Context(), j)
	vmOK(t, err)
	run := func(expect string, outcome error) Detail {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		calls := 0
		s.Execute = func(worker context.Context, ticket Task, raw string, p func(int, string) error) error {
			calls++
			if ticket.ID != j.Task || ticket.Operation != expect {
				t.Fatal("unexpected dispatch")
			}
			if live, err := s.RunningLiveVM(worker, ticket, raw); err != nil || live != j {
				t.Fatal("request changed")
			}
			if outcome == nil {
				return s.recordLiveResult(worker, ticket, raw, false)
			}
			return outcome
		}
		s.Notify = func(context.Context, string, string, string) { cancel() }
		s.work(ctx, s.db, s.anchor)
		d, err := s.db.Get(j.Task)
		vmOK(t, err)
		if calls != 1 {
			t.Fatal("execution count", calls)
		}
		return d
	}
	d := run(MoveLiveVM, errors.New("lost dispatch response"))
	if d.State != "interrupted" || d.Operation != ReconcileLiveVM {
		t.Fatal("lost handover")
	}
	closeLiveTasks(t, s)
	s = openLiveTasks(t, cfg)
	defer closeLiveTasks(t, s)
	if old, err := s.EnqueueLiveVM(t.Context(), j); err != nil || old.State != "interrupted" || old.Fresh {
		t.Fatal("duplicate retried a transfer")
	}
	match := j
	match.Revision = [32]byte{}
	updated := d.Updated
	reject := func(bad LiveVM, at string) {
		t.Helper()
		if s.RetryLiveVM(t.Context(), bad, at) == nil {
			t.Fatal("reconciliation was queued without a current review")
		}
	}
	reject(j, updated)
	reject(match, task.Created)
	for _, change := range []func(*LiveVM){
		func(b *LiveVM) { b.Principal = strings.Repeat("e", 64) },
		func(b *LiveVM) { b.AccessReview = strings.Repeat("2", 64) },
		func(b *LiveVM) { b.Plan.Review[3]++ },
		func(b *LiveVM) { b.Task = "" },
		func(b *LiveVM) { b.Initiator = uuid.NewString() },
	} {
		bad := match
		change(&bad)
		reject(bad, updated)
	}
	s.CanExecute = func() bool { return false }
	reject(match, updated)
	s.CanExecute = func() bool { return true }
	vmOK(t, s.RetryLiveVM(t.Context(), match, updated))
	reject(match, updated)
	if err := s.db.Cancel(j.Task); err != ErrConflict {
		t.Fatal("recovery was cancellable")
	}
	d = run(ReconcileLiveVM, ErrLiveVMNotStarted)
	if d.State != "interrupted" {
		t.Fatal("a refusal settled an earlier uncertain move")
	}
	reject(match, updated)
	vmOK(t, s.RetryLiveVM(t.Context(), match, d.Updated))
	d = run(ReconcileLiveVM, nil)
	if d.State != "succeeded" || d.Operation != ReconcileLiveVM {
		t.Fatal("reconciliation result")
	}
	reject(match, d.Updated)
	if busy, err := s.Busy(); err != nil || busy {
		t.Fatal("settled transfer held maintenance")
	}
	vmOK(t, s.db.ReserveHost(t.Context(), hostReceipt(), ""))
}

func TestLiveVMTaskFirstRefusalSettles(t *testing.T) {
	s := openLiveTasks(t, vmPool(t))
	defer closeLiveTasks(t, s)
	j := liveJob()
	stageLiveJob(t, s, j)
	_, err := s.EnqueueLiveVM(t.Context(), j)
	vmOK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s.Execute = func(context.Context, Task, string, func(int, string) error) error { return ErrLiveVMNotStarted }
	s.Notify = func(context.Context, string, string, string) { cancel() }
	s.work(ctx, s.db, s.anchor)
	d, err := s.db.Get(j.Task)
	vmOK(t, err)
	if d.State != "failed" || d.Operation != MoveLiveVM {
		t.Fatal("refusal became an uncertain native dispatch")
	}
}
