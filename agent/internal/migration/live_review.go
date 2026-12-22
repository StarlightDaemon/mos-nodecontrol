package migration

import (
	"crypto/sha256"
	"encoding/json"
)

// LiveProposal is constructed independently on both hosts. The request
// identifies a task at the initiator. The intent has no review digest yet.
// Never accept a locally selected disk or host qualification from a peer.
type LiveProposal struct {
	Request, Initiator string   `json:"-"`
	Intent             LivePlan `json:"-"`
}

// LiveOrder describes the two measurements. It is a review reference only.
// A trusted worker must load the separately approved plan and recheck the
// local placement before creating an offer or reserving an incoming slot.
type LiveOrder struct {
	Proposal LiveProposal `json:"-"`
	From, To [32]byte     `json:"-"`
}

func (LiveProposal) String() string     { return "[local live VM proposal]" }
func (p LiveProposal) GoString() string { return p.String() }
func (LiveOrder) String() string        { return "[private live VM order]" }
func (o LiveOrder) GoString() string    { return o.String() }

func (p LiveProposal) valid() bool {
	return validID(p.Request) && validID(p.Initiator) && p.Intent.Review == ([32]byte{}) && p.Intent.validIntent()
}

// Digest binds the session to the complete common intent without
// revealing local registration, process or device information.
func (p LiveProposal) Digest() ([32]byte, error) {
	if !p.valid() {
		return [32]byte{}, ErrAuthority
	}
	raw, _ := json.Marshal(struct {
		Protocol, Request, Initiator string
		Intent                       LivePlan
	}{"nodecontrol/live-vm-proposal/1", p.Request, p.Initiator, p.Intent})
	return sha256.Sum256(raw), nil
}

func (o LiveOrder) Plan() (LivePlan, error) {
	intent, err := o.Proposal.Digest()
	if err != nil || o.From == ([32]byte{}) || o.To == ([32]byte{}) || o.From == o.To {
		return LivePlan{}, ErrAuthority
	}
	raw, _ := json.Marshal(struct {
		Protocol         string
		Intent, From, To [32]byte
	}{"nodecontrol/live-vm-order/1", intent, o.From, o.To})
	p := o.Proposal.Intent
	p.Review = sha256.Sum256(raw)
	return p, nil
}

func (watch VMWatch) measurement(p LiveProposal, host [32]byte) [32]byte {
	intent, _ := p.Digest()
	raw, _ := json.Marshal(struct {
		Protocol, Disk, Native string
		Intent, Host           [32]byte
		Run                    VMRun
	}{"nodecontrol/live-vm-source/1", watch.guard.binding, watch.binding, intent, host, watch.run})
	return sha256.Sum256(raw)
}

// MeasureLiveSource checks the exact admitted launch without beginning a
// copy. Host must cover independently observed runtime and local controls.
// Check runs under the same short ledger lock as the ownership check.
func (watch VMWatch) MeasureLiveSource(p LiveProposal, host [32]byte, check func() error) ([32]byte, error) {
	if !p.valid() || host == ([32]byte{}) || check == nil {
		return [32]byte{}, ErrAuthority
	}
	err := watch.guard.liveEdit(func(a *authority) error {
		if !watch.canOffer(a, p.Intent) {
			return ErrAuthority
		}
		return check()
	})
	if err != nil {
		return [32]byte{}, ErrAuthority
	}
	return watch.measurement(p, host), nil
}

func (watch VMWatch) OfferReviewed(o LiveOrder, approved LivePlan, host [32]byte, check func() error) (LiveOffer, error) {
	plan, err := o.Plan()
	if err != nil || plan != approved || host == ([32]byte{}) || o.From != watch.measurement(o.Proposal, host) {
		return LiveOffer{}, ErrAuthority
	}
	// OfferLive rechecks the exact watch including attempt and revision.
	return watch.OfferLive(plan, check)
}

func (v VMGuard) measurement(p LiveProposal, host [32]byte, prior *priorLive, a *authority) [32]byte {
	intent, _ := p.Digest()
	raw, _ := json.Marshal(struct {
		Protocol, Disk, Prior string
		Intent, Host          [32]byte
		Revision              uint64
	}{"nodecontrol/live-vm-replica/1", v.binding, prior.digest(), intent, host, a.VMRevision})
	return sha256.Sum256(raw)
}

// MeasureLiveReplica may establish the empty serialization lock for a new
// guest. It never writes an ownership record, claims a disk or adopts a VM.
// Check must verify exclusion and both disk identities under that lock.
func (v VMGuard) MeasureLiveReplica(p LiveProposal, host [32]byte, old VMGuard, previous LiveRunning, check func() error) ([32]byte, error) {
	var m [32]byte
	if !p.valid() || v.ledger.Node != p.Intent.Destination || v.id != p.Intent.Workload ||
		host == ([32]byte{}) || check == nil {
		return m, ErrAuthority
	}
	prior, err := v.previousLive(old, previous, p.Intent)
	if err != nil {
		return m, ErrAuthority
	}
	err = v.replicaWriter(prior).edit(v.id, func(a *authority) error {
		if !a.canReserve(p.Intent, prior) || check() != nil {
			return ErrAuthority
		}
		m = v.measurement(p, host, prior, a)
		return nil
	})
	if err != nil {
		return [32]byte{}, ErrAuthority
	}
	return m, nil
}

// ReserveReviewed consumes one measured revision. A lost acknowledgement
// is reconciled by RecoverLive, never by replaying the original review.
func (v VMGuard) ReserveReviewed(source string, offer LiveOffer, o LiveOrder, approved LivePlan, host [32]byte,
	old VMGuard, previous LiveRunning, check func() error) (LiveSlot, error) {
	r, err := v.decideReviewed(source, offer, o, approved, host, old, previous, check, liveIncoming)
	return LiveSlot{r}, err
}

// DeclineReviewed consumes the reviewed replica revision directly into
// cancellation. An existing reservation or incoming job must instead be
// reconciled under its original receipt and exit requirements.
func (v VMGuard) DeclineReviewed(source string, offer LiveOffer, o LiveOrder, approved LivePlan, host [32]byte,
	old VMGuard, previous LiveRunning, check func() error) (LiveCancellation, error) {
	r, err := v.decideReviewed(source, offer, o, approved, host, old, previous, check, liveCancelled)
	return LiveCancellation{r}, err
}

func (v VMGuard) decideReviewed(source string, offer LiveOffer, o LiveOrder, approved LivePlan, host [32]byte,
	old VMGuard, previous LiveRunning, check func() error, phase string) (liveReceipt, error) {
	plan, err := o.Plan()
	if err != nil || plan != approved || host == ([32]byte{}) {
		return liveReceipt{}, ErrAuthority
	}
	prior, err := v.previousLive(old, previous, plan)
	if err != nil {
		return liveReceipt{}, ErrAuthority
	}
	return v.decideReplica(source, offer, plan, prior, func(a *authority) bool {
		return o.To == v.measurement(o.Proposal, host, prior, a)
	}, check, phase)
}

// CancelReviewed requires a fresh observation of the same running source
// and a durable cancellation received from the approved destination. It
// applies only before dispatch. No guest is started, resumed or stopped.
func (watch VMWatch) CancelReviewed(destination string, ack LiveCancellation, o LiveOrder, approved LivePlan, host [32]byte, check func() error) error {
	plan, err := o.Plan()
	if err != nil || plan != approved || ack.cancelled.Plan != plan || host == ([32]byte{}) || check == nil ||
		plan.Source != watch.guard.ledger.Node || plan.Workload != watch.guard.id || watch.run == (VMRun{}) {
		return ErrAuthority
	}
	return watch.guard.cancelSending(destination, ack, true, func(a *authority) error {
		if a.Live.Receipt.Slot != "" || !a.VMAdmitted || a.VMNative != watch.binding || a.run() != watch.run ||
			a.Live.Watch == 0 || a.Live.Watch+1 != watch.run.Revision {
			return ErrAuthority
		}
		// Compare the pre-offer revision without relaxing the live check
		// above. No other ledger change is allowed between these views.
		before := watch
		before.run.Revision = a.Live.Watch
		if o.From != before.measurement(o.Proposal, host) {
			return ErrAuthority
		}
		return check()
	})
}
