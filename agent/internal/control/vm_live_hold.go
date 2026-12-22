package control

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
)

func (s *Service) holdingLiveVM(j tasks.LiveVM, updated string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		t, ok, err := s.Jobs.FindLiveVM(ctx, j)
		return err == nil && ok && t.ID == j.Task && t.State == "confirming" && t.Operation == tasks.MoveLiveVM && updated != "" && t.Updated == updated
	}
}

// Only an explicit local decision may release a held task after an
// interruption. This cannot resume an already running or interrupted
// transfer. The worker must verify the saved decision independently.
func (s *Service) releaseLiveHold(ctx context.Context, request, initiator string, plan migration.LivePlan, task, updated string) (tasks.Task, error) {
	if !s.vmGate.TryLock() {
		return tasks.Task{}, errVMInUse
	}
	defer s.vmGate.Unlock()
	if s.Write == nil || s.liveVM == nil || s.liveVM.transfer == nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j, err := s.localLiveJob(ctx, request, initiator, plan)
	if err != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	j.Task = task
	auth, err := s.liveAuthority(ctx, j, s.holdingLiveVM(j, updated))
	if err != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	dir := s.Config.StateDir
	a, err := s.liveVM.open(ctx, dir, j.Proposal(), j.Node == plan.Source)
	if err != nil || !a.Local(dir, j.Node, j.Proposal()) || auth.current(ctx) != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	j.Revision, err = a.ConfirmHeld(ctx, auth.request)
	if err != nil || auth.current(ctx) != nil {
		return tasks.Task{}, tasks.ErrLiveVM
	}
	return s.Jobs.EnqueueLiveVM(ctx, j)
}

// Closing never needs a working peer. Retain any private record for
// diagnosis. The matching local task can never enter the worker queue.
func (s *Service) closeLiveHold(ctx context.Context, request, initiator string, plan migration.LivePlan, task, updated string) error {
	if !s.vmGate.TryLock() {
		return errVMInUse
	}
	defer s.vmGate.Unlock()
	if !localLive(ctx) || s.Write == nil || s.Jobs == nil || s.NodeID == nil || s.Config == nil || s.ready() != nil ||
		!id(request) || !id(task) || !id(initiator) || updated == "" {
		return tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j := tasks.LiveVM{Node: s.NodeID(), Task: task, Request: request, Initiator: initiator, Plan: plan}
	adapter := s.Write
	principal, err := adapter.AdministratorProof(ctx, request)
	if err != nil || s.Write != adapter || principal == "" || !s.currentWrite(ctx) || ctx.Err() != nil {
		return tasks.ErrLiveVM
	}
	j.Principal = principal
	return s.Jobs.AbandonLiveVM(ctx, j, updated)
}
