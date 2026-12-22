package control

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// Only the local main process can issue or withdraw an approval. The caller
// must present an exact administrator-reviewed intent from the local catalog.
// No handler, peer RPC or generic task exposes these methods.
func (s *Service) localVMAdministrator(ctx context.Context, request string) (string, func() bool, error) {
	if s.StoppedVM == nil || s.StoppedVM.catalog == nil || s.Write == nil || s.Config == nil || s.NodeID == nil ||
		ctx.Value(callerAccessKey{}) != nil || !id(request) || ctx.Err() != nil || s.ready() != nil {
		return "", nil, tasks.ErrVMTask
	}
	ctx = s.pinWrite(ctx)
	adapter, p, dir, node := s.Write, s.StoppedVM, s.Config.StateDir, s.NodeID()
	active := func() bool {
		return ctx.Err() == nil && s.Write == adapter && s.currentWrite(ctx) && s.StoppedVM == p &&
			s.Config.StateDir == dir && s.NodeID() == node
	}
	proof, err := adapter.AdministratorProof(ctx, request)
	if err != nil || proof == "" || !active() {
		return "", nil, tasks.ErrVMTask
	}
	return proof, active, nil
}

func (s *Service) RecordStoppedProposal(ctx context.Context, q vmguard.StoppedProposal) error {
	if !s.vmGate.TryLock() {
		return errVMInUse
	}
	defer s.vmGate.Unlock()
	proof, active, err := s.proposalAdministrator(ctx, q.Request, q.Intent.Source, q.Intent.Destination)
	if err != nil {
		return tasks.ErrVMTask
	}
	p := s.StoppedVM
	if p.catalog.RecordProposal(ctx, s.Config.StateDir, proof, q, p.Native, active) != nil {
		return tasks.ErrVMTask
	}
	return nil
}

// RecoverStoppedProposal is a new local administrator decision. The
// expected reference must match a locally measured and withdrawn request.
// The other server makes its own decision. Neither action schedules work.
func (s *Service) RecoverStoppedProposal(ctx context.Context, previous StoppedPlan, request string) (StoppedPlan, error) {
	var empty StoppedPlan
	if !s.vmGate.TryLock() {
		return empty, errVMInUse
	}
	defer s.vmGate.Unlock()
	if !id(previous.Request) || request == previous.Request || !hexID.MatchString(previous.Reference) {
		return empty, tasks.ErrVMTask
	}
	proof, active, err := s.proposalAdministrator(ctx, request, previous.Source, previous.Destination)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	p := s.StoppedVM
	old, err := p.catalog.Resolve(ctx, previous.Request)
	if err != nil || StoppedPlanFor(old) != previous || p.Current == nil || p.Current(ctx, old) != nil || !active() ||
		p.catalog.RecoverProposal(ctx, s.Config.StateDir, proof, old, request, p.Native, active) != nil {
		return empty, tasks.ErrVMTask
	}
	old.Request = request
	return StoppedPlanFor(old), nil
}

func (s *Service) proposalAdministrator(ctx context.Context, request, source, destination string) (string, func() bool, error) {
	principal, active, err := s.localVMAdministrator(ctx, request)
	if err != nil {
		return "", nil, tasks.ErrVMTask
	}
	eligible := func() bool {
		if !active() {
			return false
		}
		if s.NodeID() == destination {
			maintenance, err := s.maintenance()
			return err == nil && !maintenance
		}
		return s.NodeID() == source
	}
	if !eligible() {
		return "", nil, tasks.ErrVMTask
	}
	return principal, eligible, nil
}

// Withdrawal cannot wait behind a network exchange holding vmGate. The
// catalog serializes the short update and keeps the request unavailable
// across worker restarts. Ownership and any saved partial disk stay intact.
func (s *Service) WithdrawStoppedProposal(ctx context.Context, request string) error {
	_, active, err := s.localVMAdministrator(ctx, request)
	if err != nil || s.StoppedVM.catalog.WithdrawProposal(ctx, request, active) != nil {
		return tasks.ErrVMTask
	}
	return nil
}
