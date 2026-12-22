package vmguard

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// LiveOperation binds one agreed order to an independent local decision.
// It is private to the worker and must never be reconstructed from a peer
// request or the common reference alone.
type LiveOperation struct {
	order    migration.LiveOrder
	channel  migration.LiveApproval
	sender   *LiveSender
	receiver *LiveReceiver
}

func (LiveOperation) String() string     { return "[local live VM operation]" }
func (o LiveOperation) GoString() string { return o.String() }

// Authorize requires the exact plan loaded from the trusted local task.
// Check must confirm a still active worker and the local administrator's
// protected decision for this order. It must not enter the VM ledger.
// It runs again inside each locked transition and on the live channels.
func (a LiveAgreement) Authorize(ctx context.Context, approved migration.LivePlan,
	check func(context.Context, migration.LiveOrder) error) (LiveOperation, error) {
	var none LiveOperation
	if check == nil || a.agreed == nil || (a.sender == nil) == (a.receiver == nil) {
		return none, ErrTransfer
	}
	entry := a.agreed.Load()
	if entry == nil || entry.Proposal != a.proposal {
		return none, ErrTransfer
	}
	order := *entry
	plan, err := order.Plan()
	if err != nil || plan != approved {
		return none, ErrTransfer
	}
	p := a.proposal
	active := func(ctx context.Context, request, actor string, current migration.LivePlan) error {
		if ctx.Err() != nil || request != p.Request || actor != p.Initiator || current != plan ||
			check(ctx, order) != nil || a.binding.Check(ctx, a.links.peer.NodeID) != nil {
			return ErrTransfer
		}
		return ctx.Err()
	}
	if active(ctx, p.Request, p.Initiator, plan) != nil {
		return none, ErrTransfer
	}
	approval := migration.LiveApproval{StateDir: a.binding.StateDir, Request: p.Request,
		Initiator: p.Initiator, Plan: plan, Peer: a.links.peer, Current: active}
	if p.Initiator != plan.Source && p.Initiator != plan.Destination {
		approval.Controller = a.links.controller
	}
	guard := func(q LiveQualification) LiveQualification {
		return func(ctx context.Context, actual migration.LiveProposal, sending bool) ([32]byte, error) {
			if actual != p || ctx.Err() != nil || check(ctx, order) != nil {
				return [32]byte{}, ErrTransfer
			}
			return q(ctx, actual, sending)
		}
	}
	op := LiveOperation{order: order, channel: approval}
	if a.sender != nil {
		s := *a.sender
		s.qualify = guard(s.qualify)
		op.sender = &s
	} else {
		r := *a.receiver
		r.qualify = guard(r.qualify)
		op.receiver = &r
	}
	return op, nil
}

func (o LiveOperation) Channel(ctx context.Context) (migration.LiveApproval, error) {
	a := o.channel
	if a.Current == nil || a.Current(ctx, a.Request, a.Initiator, a.Plan) != nil {
		return migration.LiveApproval{}, ErrTransfer
	}
	return a, nil
}

func (o LiveOperation) Offer(ctx context.Context) (migration.LiveOffer, error) {
	if o.sender == nil {
		return migration.LiveOffer{}, ErrTransfer
	}
	return o.sender.offer(ctx, o.order, o.channel.Plan)
}

func (o LiveOperation) Reserve(ctx context.Context, source string, offer migration.LiveOffer) (migration.LiveSlot, error) {
	if o.receiver == nil {
		return migration.LiveSlot{}, ErrTransfer
	}
	return o.receiver.reserve(ctx, source, offer, o.order, o.channel.Plan)
}
