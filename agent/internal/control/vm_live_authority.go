package control

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// The shipping agent has no live platform. Only the trusted local host
// can provide the approved intent, protected registration and independent
// observations. Neither a generic command nor a peer supplies these.
type livePlatform struct {
	relay bool
	// approved and eligible run during locked ledger transitions. Require
	// the previously approved local intent, placement and host qualification.
	// Never enter a ledger or wait on a peer from either callback.
	approved func(context.Context, string, string, string) (migration.LiveProposal, error)
	eligible func(context.Context, migration.LiveProposal, bool) error
	open     func(context.Context, string, migration.LiveProposal, bool) (vmguard.LiveAgreement, error)
	transfer func(context.Context, vmguard.LiveOperation, vmguard.LiveConnector) error
	observe  func(context.Context, migration.LivePlan, bool, migration.LiveRecovery) error
}

type liveAuthority struct {
	current func(context.Context) error
	request vmguard.LiveRequest
}

func localLive(ctx context.Context) bool {
	return ctx.Err() == nil && ctx.Value(callerAccessKey{}) == nil && ctx.Value(initiatingPeerKey{}) == nil
}

// Every participating host requires its own interactive administrator.
// A third dashboard can be the initiator only through an independently
// approved proposal and a current workload grant on this host.
func (s *Service) localLiveJob(ctx context.Context, request, initiator string, plan migration.LivePlan) (tasks.LiveVM, error) {
	if plan.Review == ([32]byte{}) {
		return tasks.LiveVM{}, tasks.ErrLiveVM
	}
	j, err := s.liveParticipant(ctx, request, initiator, plan)
	if err != nil {
		return tasks.LiveVM{}, tasks.ErrLiveVM
	}
	ctx = s.pinWrite(ctx)
	j.Principal, err = s.Write.AdministratorProof(ctx, request)
	if err != nil || j.Principal == "" || !s.currentWrite(ctx) {
		return tasks.LiveVM{}, tasks.ErrLiveVM
	}
	return j, nil
}

// An initial participant has no review or task yet. This local identity
// alone cannot confirm a request, resume an operation or own a guest.
func (s *Service) liveParticipant(ctx context.Context, request, initiator string, plan migration.LivePlan) (tasks.LiveVM, error) {
	var none tasks.LiveVM
	if s == nil || !localLive(ctx) || s.liveVM == nil || s.NodeID == nil || s.Config == nil || s.Jobs == nil || s.Write == nil || s.ready() != nil {
		return none, tasks.ErrLiveVM
	}
	j := tasks.LiveVM{Node: s.NodeID(), Request: request, Initiator: initiator, Plan: plan}
	if _, err := j.Proposal().Digest(); err != nil || j.Node != plan.Source && j.Node != plan.Destination {
		return none, tasks.ErrLiveVM
	}
	if j.Initiator != j.Node {
		member, err := s.requireAccess(j.Initiator, "workload")
		if err != nil || member.Review == "" {
			return none, tasks.ErrLiveVM
		}
		j.AccessReview = member.Review
	}
	return j, nil
}

type liveChecks struct {
	current func(context.Context) error
	session uint64
}

// Bind the entire exchange to this unlock interval, account, placement,
// participant permissions, task service and local host. A fresh worker
// obtains a new session but must still match the original account proof.
func (s *Service) checkLiveParticipant(ctx context.Context, j tasks.LiveVM, active func(context.Context) bool) (liveChecks, error) {
	var none liveChecks
	if s == nil || !localLive(ctx) || s.Config == nil || s.NodeID == nil || s.Write == nil || s.Jobs == nil ||
		!s.currentWrite(ctx) || j.Node != s.NodeID() || j.Principal == "" || (j.Initiator == j.Node) != (j.AccessReview == "") {
		return none, tasks.ErrLiveVM
	}
	p, adapter, jobs, dir := s.liveVM, s.Write, s.Jobs, s.Config.StateDir
	if p == nil || p.approved == nil || p.eligible == nil || p.open == nil || p.observe == nil {
		return none, tasks.ErrLiveVM
	}
	proposal := j.Proposal()
	if _, err := proposal.Digest(); err != nil {
		return none, tasks.ErrLiveVM
	}
	source := j.Node == j.Plan.Source
	peer := j.Plan.Source
	if source {
		peer = j.Plan.Destination
	} else if j.Node != j.Plan.Destination {
		return none, tasks.ErrLiveVM
	}
	participant, err := s.requireAccess(peer, "workload")
	if err != nil || participant.Review == "" {
		return none, tasks.ErrLiveVM
	}
	session := adapter.AccessRevision()
	current := func(now context.Context) bool {
		if !localLive(now) || ctx.Err() != nil || session == 0 || s.liveVM != p || s.Write != adapter || s.Jobs != jobs ||
			s.Config == nil || s.Config.StateDir != dir || s.NodeID == nil || s.NodeID() != j.Node || adapter.AccessRevision() != session ||
			!s.currentWrite(now) || s.ready() != nil || active != nil && !active(now) {
			return false
		}
		if !source {
			if blocked, err := s.maintenance(); err != nil || blocked {
				return false
			}
		}
		if access, err := s.requireAccess(peer, "workload"); err != nil || access != participant {
			return false
		}
		if j.Initiator != j.Node {
			if access, err := s.requireAccess(j.Initiator, "workload"); err != nil || access.Review != j.AccessReview {
				return false
			}
		}
		return session == adapter.AccessRevision() && now.Err() == nil && ctx.Err() == nil
	}
	check := func(now context.Context) error {
		if !current(now) {
			return tasks.ErrLiveVM
		}
		principal, err := adapter.AdministratorProof(now, j.Request)
		if err != nil || principal != j.Principal || !current(now) {
			return tasks.ErrLiveVM
		}
		intent, err := p.approved(now, dir, j.Request, principal)
		if err != nil || intent != proposal || p.eligible(now, proposal, source) != nil || !current(now) {
			return tasks.ErrLiveVM
		}
		return nil
	}
	if check(ctx) != nil {
		return none, tasks.ErrLiveVM
	}
	return liveChecks{check, session}, nil
}

func (s *Service) liveAuthority(ctx context.Context, j tasks.LiveVM, active func(context.Context) bool) (liveAuthority, error) {
	if !id(j.Task) || j.Task == j.Request || j.Plan.Review == ([32]byte{}) {
		return liveAuthority{}, tasks.ErrLiveVM
	}
	check, err := s.checkLiveParticipant(ctx, j, active)
	if err != nil {
		return liveAuthority{}, tasks.ErrLiveVM
	}
	q := vmguard.LiveRequest{Task: j.Task, Principal: j.Principal, Session: check.session, Review: j.Plan.Review,
		Active: func(now context.Context, task, principal string, o migration.LiveOrder) error {
			plan, err := o.Plan()
			if err != nil || task != j.Task || principal != j.Principal || o.Proposal != j.Proposal() || plan != j.Plan {
				return tasks.ErrLiveVM
			}
			return check.current(now)
		}}
	return liveAuthority{check.current, q}, nil
}
