package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// The two signed downloads match by a reference specific to the planning
// exchange. Never expose a disk path, checksum or local approval in a URL,
// relay header or request. Neither direction carries a disk at this stage.
const vmProposalLimit = 64 << 10

func vmProposalReference(q vmguard.StoppedProposal) string {
	raw, _ := json.Marshal(struct {
		Protocol, Request, Initiator string
		Intent                       migration.Grant
	}{"nodecontrol/stopped-vm-proposal/1", q.Request, q.Initiator, q.Intent})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// AgreeStoppedVM is internal to each main process. It accepts only the ID
// of a locally approved proposal. A connected peer can match a waiting
// stream but cannot create a proposal, authorize a task or choose a disk.
func (s *Service) AgreeStoppedVM(ctx context.Context, request string) (StoppedPlan, error) {
	var empty StoppedPlan
	if !s.vmGate.TryLock() {
		return empty, errVMInUse
	}
	defer s.vmGate.Unlock()
	p := s.StoppedVM
	if !id(request) || ctx.Err() != nil || ctx.Value(callerAccessKey{}) != nil || s.Config == nil || s.NodeID == nil ||
		s.Write == nil || s.Jobs == nil || s.ready() != nil || p == nil || p.catalog == nil || p.Native == nil || p.Current == nil ||
		p.proposal == nil || !p.Relay || s.vmConnector() == nil {
		return empty, tasks.ErrVMTask
	}
	ctx, cancel := context.WithTimeout(s.pinWrite(ctx), 4*time.Hour)
	defer cancel()
	adapter := s.Write
	node := s.NodeID()
	state := s.Config.StateDir
	principal, err := adapter.AdministratorProof(ctx, request)
	if err != nil || principal == "" || !s.currentWrite(ctx) {
		return empty, tasks.ErrVMTask
	}
	q, err := p.proposal(ctx, state, request, principal)
	g := q.Intent
	if err != nil || q.Request != request || !id(q.Initiator) || !g.ValidVMIntent() || node != g.Source && node != g.Destination {
		return empty, tasks.ErrVMTask
	}
	authorize := func(ctx context.Context, match vmguard.StoppedProposal) error {
		if ctx.Err() != nil || q != match || s.Write != adapter || s.StoppedVM != p || s.NodeID() != node ||
			s.Config.StateDir != state || !s.currentWrite(ctx) || s.ready() != nil || !p.Relay || s.vmConnector() == nil {
			return tasks.ErrVMTask
		}
		if node == g.Destination {
			if maintenance, err := s.maintenance(); err != nil || maintenance {
				return tasks.ErrVMTask
			}
		}
		got, err := p.proposal(ctx, state, request, principal)
		if err != nil || got != q || !s.currentWrite(ctx) {
			return tasks.ErrVMTask
		}
		proof, err := adapter.AdministratorProof(ctx, request)
		if err != nil || proof != principal || !s.currentWrite(ctx) || ctx.Err() != nil {
			return tasks.ErrVMTask
		}
		return nil
	}
	agreement, err := p.catalog.PlanStopped(ctx, state, q, p.Native, authorize)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	conn, err := s.openVMStream(ctx, g.Source, g.Destination, vmProposalReference(q), vmProposalLimit, vmProposalLimit)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	ref, err := agreement.Agree(ctx, conn)
	if err != nil || !hexID.MatchString(ref) {
		return empty, tasks.ErrVMTask
	}
	o, err := p.catalog.Resolve(ctx, request)
	intent := o.Offer.Grant
	intent.Digest = ""
	if err != nil || o.Reference() != ref || o.Initiator != q.Initiator || intent != g ||
		p.Current(ctx, o) != nil || authorize(ctx, q) != nil {
		return empty, tasks.ErrVMTask
	}
	return StoppedPlanFor(o), nil
}
