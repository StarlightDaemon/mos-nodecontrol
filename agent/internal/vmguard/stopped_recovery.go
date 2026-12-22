package vmguard

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

// RecoverProposal is a fresh local decision for a measured move. Only the
// request ID changes. The previous approval must already be withdrawn here.
// Both endpoints must independently issue matching replacements before the
// ordinary dashboard review and confirmation can succeed.
func (c *StoppedCatalog) RecoverProposal(ctx context.Context, state, principal string, old StoppedOrder, request string, native NativeExclusion, active func() bool) error {
	if !canonical(old.Request) || !canonical(request) || old.Request == request {
		return ErrTransfer
	}
	intent := old.Offer.Grant
	intent.Digest = ""
	p := StoppedProposal{request, old.Initiator, intent}
	return c.recordProposal(ctx, state, principal, p, native, active, &old)
}

// Called also inside a transfer. Reading the terminal marker and both
// immutable measurements must never reenter native or ledger locks.
func (c *StoppedCatalog) verifyPrevious(v vault, next StoppedOrder, previous string, r *recordedProposal) error {
	if previous == next.Request || r.Request != next.Request || r.Initiator != next.Initiator {
		return ErrTransfer
	}
	closed, err := c.readProposal(v.dir, previous)
	if err != nil || closed != (recordedProposal{Request: previous, Withdrawn: true}) {
		return ErrTransfer
	}
	old, err := c.readOrder(v.dir, previous)
	next.Request = previous
	intent := old.Offer.Grant
	intent.Digest = ""
	if err != nil || old != next || r.Intent != intent {
		return ErrTransfer
	}
	r.Previous, r.Reference = previous, old.Reference()
	return nil
}

// Publish the exact copy before the approval. A crash in between leaves
// only an inert order. Do not attach an order to an unrelated approval,
// even if its request ID and workload happen to match.
func (c *StoppedCatalog) saveRecovery(ctx context.Context, v vault, next StoppedOrder, r recordedProposal) error {
	var st unix.Stat_t
	switch unix.Fstatat(int(v.dir.Fd()), proposalName(next.Request), &st, unix.AT_SYMLINK_NOFOLLOW) {
	case nil:
		existing, err := c.readProposal(v.dir, next.Request)
		if err != nil || existing != r {
			return ErrTransfer
		}
		return c.Current(ctx, next)
	case unix.ENOENT:
		return c.publishOrder(ctx, v, next)
	default:
		return ErrTransfer
	}
}

// Read only local metadata under exclusion. Never hash a whole disk in
// the consent critical section. The transfer must verify every byte again
// before accepting a grant, even when it reuses a complete local file.
func (x stoppedSelection) checkRecovery(ctx context.Context, v vault, o StoppedOrder) error {
	e := x.endpoint
	if _, err := e.validate(o); err != nil {
		return ErrTransfer
	}
	grant := o.Offer.Grant
	if e.sending {
		guard, err := x.source.guardAt(v)
		if err != nil || guard.CheckStoppedRecovery(grant) != nil {
			return ErrTransfer
		}
		return nil
	}
	ledger := migration.Ledger{Node: e.ledger.Node, Dir: v.path()}
	phase, _, g, err := ledger.Inspect(e.intent.Workload)
	if err != nil {
		return ErrTransfer
	}
	empty := e.prior == (migration.Grant{}) && phase == "" || e.prior != (migration.Grant{}) && phase == "transferred" && g == e.prior
	if !empty && ((phase != "prepared" && phase != "owner") || g != grant) {
		return ErrTransfer
	}
	slot := x.target.Slot
	dir, err := slot.holdDirectory()
	if err != nil {
		return ErrTransfer
	}
	defer dir.Close()
	if slot.vacant(dir) {
		// A partial incoming file is still private. The receiving path
		// will check its own marker and prefix before resuming the copy.
		if !empty {
			return ErrTransfer
		}
		return nil
	}
	loc, err := slot.locate(ctx, dir, o.Offer)
	if err != nil {
		return ErrTransfer
	}
	defer loc.close()
	if loc.incoming || slot.checkReceipt(dir, Staged{slot.parent, o.Offer, loc.id}, false) != nil || !loc.current() {
		return ErrTransfer
	}
	if empty {
		// Installation can stop after rename but before the ledger write.
		// Only the normal installer may finish it with the original offer.
		return nil
	}
	current, err := slot.d.inspect(slot.a, slot.sys)
	if err != nil || !loc.accessible {
		return ErrTransfer
	}
	guard, err := ledger.BindVM(e.intent.Workload, current.binding)
	if err != nil || guard.CheckStoppedRecovery(grant) != nil || !loc.current() {
		return ErrTransfer
	}
	return nil
}
