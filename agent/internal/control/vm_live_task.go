package control

import (
	"context"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

// The review is local process state. A request or a saved common reference
// cannot manufacture a ticket. The two hosts allocate different task IDs.
type liveTicket struct {
	job     tasks.LiveVM
	review  vmguard.LiveReview
	current func(*Service) bool
}

func (liveTicket) String() string     { return "[pending local live VM task]" }
func (t liveTicket) GoString() string { return t.String() }

func (s *Service) reviewLiveVM(ctx context.Context, a vmguard.LiveAgreement, o migration.LiveOrder) (liveTicket, error) {
	var none liveTicket
	if !s.vmGate.TryLock() {
		return none, errVMInUse
	}
	defer s.vmGate.Unlock()
	plan, err := o.Plan()
	if err != nil || s.Write == nil {
		return none, tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j, err := s.localLiveJob(ctx, o.Proposal.Request, o.Proposal.Initiator, plan)
	if err != nil || !a.Local(s.Config.StateDir, j.Node, j.Proposal()) {
		return none, tasks.ErrLiveVM
	}
	j.Task = uuid.NewString()
	auth, err := s.liveAuthority(ctx, j, nil)
	if err != nil || s.liveVM.transfer == nil {
		return none, tasks.ErrLiveVM
	}
	adapter, host, jobs, dir := s.Write, s.liveVM, s.Jobs, s.Config.StateDir
	session := auth.request.Session
	current := func(actual *Service) bool {
		return actual == s && s.Write == adapter && s.liveVM == host && s.Jobs == jobs && s.Config != nil && s.Config.StateDir == dir && adapter.AccessRevision() == session
	}
	r, err := a.ReviewLive(ctx, auth.request)
	if err != nil || !current(s) || auth.current(ctx) != nil {
		return none, tasks.ErrLiveVM
	}
	return liveTicket{j, r, current}, nil
}

func (s *Service) confirmLiveVM(ctx context.Context, t liveTicket) (tasks.Task, error) {
	if !s.vmGate.TryLock() {
		return tasks.Task{}, errVMInUse
	}
	defer s.vmGate.Unlock()
	if t.current == nil || !t.current(s) || s.Write == nil || s.liveVM == nil || s.liveVM.transfer == nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j := t.job
	auth, err := s.liveAuthority(ctx, j, nil)
	if err != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	if prior, ok, err := s.Jobs.FindLiveVM(ctx, j); err != nil || ok {
		return prior, err
	}
	if t.review.Recheck(ctx, auth.request) != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	held, err := s.Jobs.HoldLiveVM(ctx, j)
	if err != nil || !held.Fresh || held.State != "confirming" {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	// Never confirm a replacement task. Check the held row on every
	// authority callback, including the final read after publication.
	auth, err = s.liveAuthority(ctx, j, s.holdingLiveVM(j, held.Updated))
	if err != nil || !t.current(s) {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	revision, err := t.review.Confirm(ctx, auth.request)
	if err != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	if !t.current(s) || auth.current(ctx) != nil {
		_ = t.review.Withdraw(revision)
		return tasks.Task{}, tasks.ErrLiveVM
	}
	j.Revision = revision
	return s.Jobs.EnqueueLiveVM(ctx, j)
}

// Check the existing request before creating any new local confirmation.
// Status lookup intentionally needs neither the decision nor a task ID.
func (s *Service) liveStatus(ctx context.Context, request, initiator string, plan migration.LivePlan) (tasks.Task, bool, error) {
	j, err := s.localLiveJob(ctx, request, initiator, plan)
	if err != nil {
		return tasks.Task{}, false, tasks.ErrLiveVM
	}
	return s.Jobs.FindLiveVM(ctx, j)
}

func (s *Service) retryLiveVM(ctx context.Context, request, initiator string, plan migration.LivePlan, task, updated string) error {
	if !s.vmGate.TryLock() {
		return errVMInUse
	}
	defer s.vmGate.Unlock()
	if s.Write == nil {
		return tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j, err := s.localLiveJob(ctx, request, initiator, plan)
	if err != nil {
		return tasks.ErrLiveVM
	}
	j.Task = task
	if _, err = s.liveAuthority(ctx, j, nil); err != nil {
		return tasks.ErrLiveVM
	}
	return s.Jobs.RetryLiveVM(ctx, j, updated)
}

func (s *Service) executeLiveVM(ctx context.Context, t tasks.Task, raw string, progress func(int, string) error) error {
	if !localLive(ctx) || s.liveVM == nil || s.Write == nil || s.Jobs == nil || progress == nil {
		return tasks.ErrLiveVMNotStarted
	}
	ctx, cancel := context.WithTimeout(s.pinWrite(ctx), 4*time.Hour)
	defer cancel()
	job, err := s.Jobs.RunningLiveVM(ctx, t, raw)
	if err != nil {
		return tasks.ErrLiveVMNotStarted
	}
	active := func(now context.Context) bool {
		current, err := s.Jobs.RunningLiveVM(now, t, raw)
		return err == nil && current == job
	}
	auth, err := s.liveAuthority(ctx, job, active)
	if err != nil || progress(20, "checking local approval") != nil {
		return tasks.ErrLiveVMNotStarted
	}
	host := s.liveVM
	source := job.Node == job.Plan.Source
	a, err := host.open(ctx, s.Config.StateDir, job.Proposal(), source)
	if err != nil || !a.Local(s.Config.StateDir, job.Node, job.Proposal()) || auth.current(ctx) != nil {
		return tasks.ErrLiveVMNotStarted
	}

	// A recovered worker never receives a transfer handle. It can only
	// check existing receipts against independent local observations.
	inspection, err := a.InspectLive(ctx, auth.request, job.Revision)
	if err != nil {
		return tasks.ErrLiveVMNotStarted
	}
	switch t.Operation {
	case tasks.MoveLiveVM:
		if host.transfer == nil {
			return tasks.ErrLiveVMNotStarted
		}
		op, err := a.ResumeLive(ctx, auth.request, job.Revision)
		if err != nil || auth.current(ctx) != nil {
			return tasks.ErrLiveVMNotStarted
		}
		connect := s.liveConnector(ctx, job.Proposal(), auth.current)
		if connect == nil {
			return tasks.ErrLiveVMNotStarted
		}
		if host.transfer(ctx, op, connect) != nil {
			return tasks.ErrLiveVM
		}
	case tasks.ReconcileLiveVM:
	default:
		return tasks.ErrLiveVMNotStarted
	}
	if progress(90, "verifying live VM ownership") != nil || s.Jobs.RecordLiveResult(ctx, t, raw, inspection, func(now context.Context, r migration.LiveRecovery) error {
		if auth.current(now) != nil {
			return tasks.ErrLiveVM
		}
		return host.observe(now, job.Plan, source, r)
	}) != nil || auth.current(ctx) != nil {
		return tasks.ErrLiveVM
	}
	return nil
}
