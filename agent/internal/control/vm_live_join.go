package control

import (
	"context"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
)

// Read the locally approved intent by request ID. A proposal supplied by
// a dashboard, saved task, or relay response cannot start this exchange.
func (s *Service) initialLive(ctx context.Context, request string) (tasks.LiveVM, liveChecks, error) {
	var none tasks.LiveVM
	if s == nil || !id(request) || !localLive(ctx) || s.Config == nil || s.NodeID == nil || s.Jobs == nil ||
		s.Write == nil || !s.currentWrite(ctx) || s.ready() != nil || !s.relayEnabled(vmLiveRelay) {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	host, adapter, jobs, dir, node := s.liveVM, s.Write, s.Jobs, s.Config.StateDir, s.NodeID()
	if host.approved == nil || host.transfer == nil || host.open == nil || host.eligible == nil || host.observe == nil {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	bound := func(now context.Context) bool {
		return ctx.Err() == nil && localLive(now) && s.liveVM == host && s.relayEnabled(vmLiveRelay) && host.transfer != nil &&
			s.Write == adapter && s.Jobs == jobs && s.Config != nil && s.Config.StateDir == dir &&
			s.NodeID != nil && s.NodeID() == node && s.currentWrite(ctx)
	}
	principal, err := adapter.AdministratorProof(ctx, request)
	if err != nil || principal == "" || !bound(ctx) {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	q, err := host.approved(ctx, dir, request, principal)
	if err != nil || q.Request != request || !bound(ctx) {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	if _, err := q.Digest(); err != nil {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	j, err := s.liveParticipant(ctx, request, q.Initiator, q.Intent)
	if err != nil || j.Node != node || j.Proposal() != q || !bound(ctx) {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	j.Principal = principal
	// An existing hold or an uncertain transfer requires its own recovery
	// action. Do not contact a participant again to reconstruct the order.
	unused := func(now context.Context) bool {
		if !bound(now) {
			return false
		}
		_, found, err := jobs.FindLiveVM(now, j)
		return err == nil && !found && bound(now)
	}
	check, err := s.checkLiveParticipant(ctx, j, unused)
	if err != nil {
		return none, liveChecks{}, tasks.ErrLiveVM
	}
	return j, check, nil
}

// Each endpoint calls this locally. It can produce an expiring local
// ticket, never a queued job or permission to offer, reserve or dispatch.
func (s *Service) reviewLiveVM(ctx context.Context, request string) (liveTicket, error) {
	var none liveTicket
	if s == nil || s.Write == nil || !localLive(ctx) {
		return none, tasks.ErrLiveVM
	}
	if !s.vmGate.TryLock() {
		return none, errVMInUse
	}
	defer s.vmGate.Unlock()
	ctx, cancel := context.WithTimeout(s.pinWrite(ctx), time.Minute)
	defer cancel()
	j, check, err := s.initialLive(ctx, request)
	if err != nil {
		return none, tasks.ErrLiveVM
	}
	q, dir := j.Proposal(), s.Config.StateDir
	a, err := s.liveVM.open(ctx, dir, q, j.Node == q.Intent.Source)
	if err != nil || !a.Local(dir, j.Node, q) || check.current(ctx) != nil {
		return none, tasks.ErrLiveVM
	}
	o, err := a.JoinLive(ctx, s.liveConnector(ctx, q, check.current))
	if err != nil || o.Proposal != q || check.current(ctx) != nil {
		return none, tasks.ErrLiveVM
	}
	ticket, err := s.pendingLiveVM(ctx, a, o)
	if err != nil || ticket.job.Principal != j.Principal || ticket.job.AccessReview != j.AccessReview || check.current(ctx) != nil {
		return none, tasks.ErrLiveVM
	}
	return ticket, nil
}
