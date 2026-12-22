package vmguard

import (
	"context"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// LiveInspection is the only VM capability handed to a restarted worker.
// It has no offer, reservation, channel, native dispatch or resume method.
// Observations are local snapshots. They confer no permission to start.
type LiveInspection struct {
	read            func(context.Context) (migration.LiveRecovery, error)
	source          bool
	task, principal string
	revision        [32]byte
	proposal        migration.LiveProposal
	plan            migration.LivePlan
}

func (LiveInspection) String() string     { return "[local VM inspection]" }
func (x LiveInspection) GoString() string { return x.String() }

func (a LiveAgreement) InspectLive(ctx context.Context, q LiveRequest, revision [32]byte) (LiveInspection, error) {
	order, err := a.loadLive(ctx, q, revision)
	if err != nil {
		return LiveInspection{}, ErrTransfer
	}
	plan, err := order.Plan()
	if err != nil {
		return LiveInspection{}, ErrTransfer
	}
	source := a.sender != nil
	node := plan.Destination
	if source {
		node = plan.Source
	}
	read := func(ctx context.Context) (migration.LiveRecovery, error) {
		var result migration.LiveRecovery
		_, err := a.withLiveDecision(ctx, q, revision, func(c catalog, dir *os.File, actual migration.LiveOrder) error {
			if order != actual || c.Node != node || !plan.MatchesStorage(source, c.Encrypted) || ctx.Err() != nil {
				return ErrTransfer
			}
			l := migration.Ledger{Node: node, Dir: (vault{dir: dir}).path()}
			for _, g := range c.Guests {
				if g.Workload != plan.Workload {
					continue
				}
				binding, ok := digest32(g.Binding)
				if !ok || g.Bytes != plan.Bytes {
					return ErrTransfer
				}
				guard, err := l.BindVM(g.Workload, binding)
				if err != nil {
					return ErrTransfer
				}
				result, err = guard.RecoverLive(plan)
				return err
			}
			return ErrTransfer
		})
		if err != nil {
			return migration.LiveRecovery{}, ErrTransfer
		}
		again, err := a.loadLive(ctx, q, revision)
		if err != nil || again != order || ctx.Err() != nil {
			return migration.LiveRecovery{}, ErrTransfer
		}
		return result, nil
	}
	return LiveInspection{read: read, source: source, task: q.Task, principal: q.Principal, revision: revision, proposal: order.Proposal, plan: plan}, nil
}

// Matches binds the independent local inspection to this exact task.
// Possessing the common plan alone can never settle a different job.
func (x LiveInspection) Matches(task, principal, node string, revision [32]byte, proposal migration.LiveProposal, plan migration.LivePlan) bool {
	return x.read != nil && x.task == task && x.principal == principal && x.revision == revision &&
		x.proposal == proposal && x.plan == plan &&
		(x.source && node == plan.Source || !x.source && node == plan.Destination)
}

// Outcome identifies the local result only after independent observation
// and a matching reread. An error leaves both possible outcomes unresolved.
func (x LiveInspection) Outcome(ctx context.Context, observe func(context.Context, migration.LiveRecovery) error) (cancelled bool, err error) {
	r, err := x.Read(ctx)
	if err != nil || x.verifyState(ctx, r, observe) != nil {
		return false, ErrTransfer
	}
	return r.Cancellation != (migration.LiveCancellation{}), nil
}

func (x LiveInspection) Read(ctx context.Context) (migration.LiveRecovery, error) {
	if x.read == nil || ctx.Err() != nil {
		return migration.LiveRecovery{}, ErrTransfer
	}
	return x.read(ctx)
}

// Verified requires a durable final receipt for this role, independent
// evidence of the corresponding native state and the same local result
// after that observation. A lost acknowledgement remains unresolved.
func (x LiveInspection) Verified(ctx context.Context, observe func(context.Context, migration.LiveRecovery) error) error {
	return x.verify(ctx, migration.LiveCancellation{}, observe)
}

// VerifiedCancellation requires the exact local receipt and an independent
// observation of the original running source or the isolated destination.
// It never proves completion on the other node or authorizes native work.
func (x LiveInspection) VerifiedCancellation(ctx context.Context, ack migration.LiveCancellation, observe func(context.Context, migration.LiveRecovery) error) error {
	if ack == (migration.LiveCancellation{}) {
		return ErrTransfer
	}
	return x.verify(ctx, ack, observe)
}

func (x LiveInspection) verify(ctx context.Context, ack migration.LiveCancellation, observe func(context.Context, migration.LiveRecovery) error) error {
	before, err := x.Read(ctx)
	if err != nil || before.Cancellation != ack {
		return ErrTransfer
	}
	return x.verifyState(ctx, before, observe)
}

func (x LiveInspection) verifyState(ctx context.Context, before migration.LiveRecovery, observe func(context.Context, migration.LiveRecovery) error) error {
	if observe == nil || ctx.Err() != nil {
		return ErrTransfer
	}
	if before.Cancellation != (migration.LiveCancellation{}) {
		if before.SourceExited || before.SourceKept != x.source || before.DispatchRecorded {
			return ErrTransfer
		}
	} else if x.source {
		if !before.Confirmed || before.Grant == (migration.LiveGrant{}) {
			return ErrTransfer
		}
	} else if before.Running == (migration.LiveRunning{}) {
		return ErrTransfer
	}
	if observe(ctx, before) != nil || ctx.Err() != nil {
		return ErrTransfer
	}
	after, err := x.Read(ctx)
	if err != nil || after != before || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}
