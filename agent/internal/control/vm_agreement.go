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

func vmProposalReference(protocol string, q vmguard.StoppedProposal) string {
	raw, _ := json.Marshal(struct {
		Protocol, Request, Initiator string
		Intent                       migration.Grant
	}{protocol, q.Request, q.Initiator, q.Intent})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type localVMProposal struct {
	state, principal string
	approved         vmguard.StoppedProposal
	active           func() bool
	authorize        func(context.Context, vmguard.StoppedProposal) error
}

func (localVMProposal) String() string     { return "[private VM approval]" }
func (p localVMProposal) GoString() string { return p.String() }

func (s *Service) proposalSession(ctx context.Context, request string) (localVMProposal, error) {
	var empty localVMProposal
	p := s.StoppedVM
	if s.Jobs == nil || p == nil || p.Native == nil || p.Current == nil ||
		p.proposal == nil || !p.Relay || s.vmConnector() == nil {
		return empty, tasks.ErrVMTask
	}
	principal, current, err := s.localVMAdministrator(ctx, request)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	adapter := s.Write
	node := s.NodeID()
	state := s.Config.StateDir
	q, err := p.proposal(ctx, state, request, principal)
	g := q.Intent
	if err != nil || q.Request != request || !id(q.Initiator) || !g.ValidVMIntent() || node != g.Source && node != g.Destination {
		return empty, tasks.ErrVMTask
	}
	active := func() bool {
		if !current() || s.ready() != nil || !p.Relay || s.vmConnector() == nil {
			return false
		}
		if node == g.Destination {
			maintenance, err := s.maintenance()
			return err == nil && !maintenance
		}
		return true
	}
	authorize := func(ctx context.Context, match vmguard.StoppedProposal) error {
		if ctx.Err() != nil || q != match || !active() {
			return tasks.ErrVMTask
		}
		got, err := p.proposal(ctx, state, request, principal)
		if err != nil || got != q || !active() {
			return tasks.ErrVMTask
		}
		proof, err := adapter.AdministratorProof(ctx, request)
		if err != nil || proof != principal || !active() || ctx.Err() != nil {
			return tasks.ErrVMTask
		}
		return nil
	}
	return localVMProposal{state, principal, q, active, authorize}, nil
}

// FenceStoppedVM requires a separate local decision on each host. A peer
// cannot initiate it. Confirm the exact proposal before the source blocks
// new launches. This never stops a guest, starts a task or moves a disk.
func (s *Service) FenceStoppedVM(ctx context.Context, q vmguard.StoppedProposal) error {
	if !s.vmGate.TryLock() {
		return errVMInUse
	}
	defer s.vmGate.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	local, err := s.proposalSession(ctx, q.Request)
	if err != nil || local.approved != q {
		return tasks.ErrVMTask
	}
	p := s.StoppedVM
	authorize := func(ctx context.Context, got vmguard.StoppedProposal) error {
		if p.preflight == nil || local.authorize(ctx, got) != nil || p.preflight(ctx, got) != nil || !local.active() {
			return tasks.ErrVMTask
		}
		return ctx.Err()
	}
	f, err := p.catalog.PlanFence(ctx, local.state, local.principal, q, p.Native, authorize, local.active)
	if err != nil {
		return tasks.ErrVMTask
	}
	ref := vmProposalReference("nodecontrol/stopped-vm-fence/1", q)
	conn, err := s.openVMStream(ctx, q.Intent.Source, q.Intent.Destination, ref, vmProposalLimit, vmProposalLimit)
	if err != nil || f.Fence(ctx, conn) != nil || local.authorize(ctx, q) != nil {
		return tasks.ErrVMTask
	}
	return nil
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
	ctx, cancel := context.WithTimeout(ctx, 4*time.Hour)
	defer cancel()
	local, err := s.proposalSession(ctx, request)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	p, q := s.StoppedVM, local.approved
	g := q.Intent
	agreement, err := p.catalog.PlanStopped(ctx, local.state, q, p.Native, local.authorize)
	if err != nil {
		return empty, tasks.ErrVMTask
	}
	reference := vmProposalReference("nodecontrol/stopped-vm-proposal/1", q)
	conn, err := s.openVMStream(ctx, g.Source, g.Destination, reference, vmProposalLimit, vmProposalLimit)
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
		p.Current(ctx, o) != nil || local.authorize(ctx, q) != nil {
		return empty, tasks.ErrVMTask
	}
	return StoppedPlanFor(o), nil
}
