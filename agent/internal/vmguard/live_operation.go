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
	ledger   liveLedger
}

func (LiveOperation) String() string     { return "[local live VM operation]" }
func (o LiveOperation) GoString() string { return o.String() }

// authorize requires the exact order loaded from the protected record.
// Check must confirm a still active worker and the local administrator's
// protected decision for this order. It must not enter the VM ledger.
// It runs again inside each locked transition and on the live channels.
func (a LiveAgreement) authorize(ctx context.Context, order migration.LiveOrder,
	check func(context.Context, migration.LiveOrder) error) (LiveOperation, error) {
	var none LiveOperation
	if check == nil || order.Proposal != a.proposal || (a.sender == nil) == (a.receiver == nil) {
		return none, ErrTransfer
	}
	plan, err := order.Plan()
	if err != nil {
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

func (o LiveOperation) checkedChannel(ctx context.Context) (migration.LiveApproval, error) {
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

// Decline consumes this destination's measured placement without ever
// creating an admissible slot. It requires the authenticated offer and
// the same local exclusion checks as a reservation. A lost reply must
// be read from the protected ledger, never regenerated from the offer.
func (o LiveOperation) Decline(ctx context.Context, source string, offer migration.LiveOffer) (migration.LiveCancellation, error) {
	r := o.receiver
	if r == nil || source != o.channel.Plan.Source {
		return migration.LiveCancellation{}, ErrTransfer
	}
	var reply migration.LiveCancellation
	err := r.observe(ctx, o.order.Proposal, func(target, old migration.VMGuard, host [32]byte, check func() error) error {
		var err error
		reply, err = target.DeclineReviewed(source, offer, o.order, o.channel.Plan, host, old, r.previous, check)
		return err
	})
	if err != nil {
		return migration.LiveCancellation{}, ErrTransfer
	}
	return reply, nil
}

// CancelOffer only keeps a verified, already running source. This path
// cannot settle a dispatched job, start another guest or perform a resume.
func (o LiveOperation) CancelOffer(ctx context.Context, destination string, declined migration.LiveCancellation) error {
	if o.sender == nil || destination != o.channel.Plan.Destination {
		return ErrTransfer
	}
	return o.sender.observe(ctx, o.order.Proposal, func(w migration.VMWatch, host [32]byte, check func() error) error {
		return w.CancelReviewed(destination, declined, o.order, o.channel.Plan, host, check)
	})
}
