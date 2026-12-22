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
	principal, active, err := s.localVMAdministrator(ctx, q.Request)
	if err != nil {
		return tasks.ErrVMTask
	}
	p := s.StoppedVM
	eligible := func() bool {
		if !active() {
			return false
		}
		if s.NodeID() == q.Intent.Destination {
			maintenance, err := s.maintenance()
			return err == nil && !maintenance
		}
		return s.NodeID() == q.Intent.Source
	}
	if !eligible() || p.catalog.RecordProposal(ctx, s.Config.StateDir, principal, q, p.Native, eligible) != nil {
		return tasks.ErrVMTask
	}
	return nil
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
