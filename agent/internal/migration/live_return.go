package migration

import (
	"crypto/sha256"
	"encoding/json"
)

// Name the prior decision without putting local disk identity or a
// previous authority record in a source request.
func (r LiveRunning) Previous() string {
	if !r.active.validGrant() {
		return ""
	}
	raw, _ := json.Marshal(r.active)
	return liveDigest(sha256.Sum256(raw))
}

func (a authority) returnPlan(p LivePlan) bool {
	if a.Transfer.ProtectedVM && !p.SourceEncrypted ||
		a.Origin != (liveReceipt{}) && !p.MatchesStorage(true, a.Origin.Plan.DestinationEncrypted) {
		return false
	}
	if a.Origin.Plan.Source != p.Destination {
		return p.Previous == ""
	}
	return p.Previous != "" && p.Previous == (LiveRunning{a.Origin}).Previous() && p.Transaction != a.Origin.Plan.Transaction &&
		p.Layout == a.Origin.Plan.Layout && p.Bytes == a.Origin.Plan.Bytes && p.reversesStorage(a.Origin.Plan)
}

type priorLive struct {
	binding string
	receipt liveReceipt
}

func (p *priorLive) digest() string {
	if p == nil {
		return ""
	}
	raw, _ := json.Marshal(struct {
		Retained string
		Previous liveReceipt
	}{p.binding, p.receipt})
	return liveDigest(sha256.Sum256(raw))
}

// ReserveLiveReturn requires the opposite direction, the exact previous
// confirmed handover and a new registration in the same local vault.
// The destination must keep the original file intact, recheck its
// identity and prepare an isolated full replica under a new binding.
// A missing ledger or a different old approval cannot create a new owner.
func (v VMGuard) ReserveLiveReturn(old VMGuard, previous LiveRunning, source string, offer LiveOffer, approved LivePlan, isolated func() error) (LiveSlot, error) {
	prior, err := v.previousLive(old, previous, approved)
	if err != nil || prior == nil {
		return LiveSlot{}, ErrAuthority
	}
	return v.reserveLive(source, offer, approved, prior, nil, isolated)
}

func (v VMGuard) previousLive(old VMGuard, previous LiveRunning, approved LivePlan) (*priorLive, error) {
	if approved.Previous == "" && old == (VMGuard{}) && previous == (LiveRunning{}) {
		return nil, nil
	}
	last := previous.active.Plan
	if v.ledger != old.ledger || v.id != old.id || !validVMBinding(old.binding) || old.binding == v.binding ||
		!previous.active.validGrant() || last.Workload != v.id || last.Source != v.ledger.Node || last.Destination != approved.Source ||
		last.Transaction == approved.Transaction || last.Epoch != approved.Epoch-1 || approved.Previous != previous.Previous() ||
		last.Layout != approved.Layout || last.Bytes != approved.Bytes || !approved.reversesStorage(last) {
		return nil, ErrAuthority
	}
	return &priorLive{old.binding, previous.active}, nil
}
