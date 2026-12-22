package migration

import (
	"bytes"
	"encoding/json"
)

// Only durable replies cross this channel. LiveStream, a one-use local
// dispatch, is deliberately absent even though it also contains a slot.
type durableReply interface {
	LiveOffer | LiveSlot | LivePause | LiveGrant | LiveRunning | LiveCancellation
}

type replyKind byte

const (
	replyOffer replyKind = iota + 1
	replySlot
	replyPause
	replyGrant
	replyRunning
	replyCancelled
	replyLimit = 256
)

func kindOf[T durableReply]() replyKind {
	var zero T
	switch any(zero).(type) {
	case LiveOffer:
		return replyOffer
	case LiveSlot:
		return replySlot
	case LivePause:
		return replyPause
	case LiveGrant:
		return replyGrant
	case LiveRunning:
		return replyRunning
	case LiveCancellation:
		return replyCancelled
	}
	return 0
}

func (k replyKind) sourceSends() bool { return k == replyOffer || k == replyGrant }

func (k replyKind) valid(r liveReceipt) bool {
	switch k {
	case replyOffer:
		return r.validOffer() && r == r.offer()
	case replySlot, replyCancelled:
		return r.validSlot() && r == r.slot()
	case replyPause:
		return r.validPause() && r == r.paused()
	case replyGrant, replyRunning:
		return r.validGrant()
	}
	return false
}

// Do not let a caller supply an outbound receipt. Read the reply from
// the current record. Never go back to an earlier stage of the handover.
func (v VMGuard) outbox(plan LivePlan, k replyKind) (liveReceipt, error) {
	m, err := v.RecoverLive(plan)
	if err != nil {
		return liveReceipt{}, ErrAuthority
	}
	var r liveReceipt
	switch k {
	case replyOffer:
		if !m.DispatchRecorded && !m.SourceExited {
			r = m.Offer.offered
		}
	case replySlot:
		if m.Phase == liveIncoming {
			r = m.Slot.r
		}
	case replyPause:
		r = m.Pause.paused
	case replyGrant:
		if m.Phase == liveSent && !m.Confirmed {
			r = m.Grant.granted
		}
	case replyRunning:
		r = m.Running.active
	case replyCancelled:
		if m.Phase == liveCancelled {
			r = m.Cancellation.cancelled
		}
	}
	if !k.valid(r) || r.Plan != plan {
		return liveReceipt{}, ErrAuthority
	}
	return r, nil
}

// Check compatibility with the receiving ledger before returning a
// receipt. This read cannot reserve storage, dispatch a copy or resume
// a guest. The actual transition checks everything again under its lock.
func (v VMGuard) expects(k replyKind, r liveReceipt) bool {
	if !k.valid(r) || r.Plan.Workload != v.id {
		return false
	}
	if k == replyOffer {
		// A first reservation may have no record yet. ReserveLive and
		// ReserveLiveReturn verify the actual local disk and any previous
		// owner, cancelled attempt or matching reservation.
		phase, epoch, _, err := v.ledger.Inspect(v.id)
		if err != nil {
			return false
		}
		switch phase {
		case "":
			return r.Plan.Previous == ""
		case liveSent:
			// The return uses a new disk binding. Check the previous
			// confirmed receipt here. ReserveLiveReturn will also require
			// the independently approved original registration.
			a, err := v.ledger.readRecord(v.id)
			if err != nil || a.Phase != liveSent || a.Epoch != epoch || !a.Live.Confirmed || a.VMBinding == v.binding {
				return false
			}
			// Reopen the prior binding under exclusion. The earlier
			// inspection alone cannot pin a revision across reads.
			prior := VMGuard{v.ledger, v.id, a.VMBinding}
			return prior.liveEdit(func(locked *authority) error {
				old := locked.Live.Receipt
				if *locked != a || r.Plan.Previous == "" || (LiveRunning{old}).Previous() != r.Plan.Previous ||
					old.Plan.Source != r.Plan.Destination || old.Plan.Destination != r.Plan.Source ||
					old.Plan.Transaction == r.Plan.Transaction || old.Plan.Layout != r.Plan.Layout ||
					old.Plan.Bytes != r.Plan.Bytes || !r.Plan.reversesStorage(old.Plan) || epoch != r.Plan.Epoch-1 {
					return ErrAuthority
				}
				return nil
			}) == nil
		case liveIncoming:
			now, err := v.RecoverLive(r.Plan)
			return err == nil && now.Phase == liveIncoming && now.Slot.r.offer() == r
		case liveCancelled:
			// A new transaction may use the unchanged owner epoch. It
			// must supply a fresh source attempt, even for the same plan.
			return v.liveEdit(func(a *authority) error {
				old := a.Live.Receipt
				if a.Phase != liveCancelled || a.Epoch != r.Plan.Epoch || old.Session == r.Session ||
					old.Plan.Source != r.Plan.Source || old.Plan.Previous != r.Plan.Previous || old.Plan.recordVersion() != r.Plan.recordVersion() {
					return ErrAuthority
				}
				return nil
			}) == nil
		}
		return false
	}
	return v.liveEdit(func(a *authority) error {
		current := a.Live.Receipt
		switch k {
		case replySlot:
			if a.Phase == liveSending && !a.VMExited && current == r.offer() {
				return nil
			}
		case replyPause:
			if a.Phase == liveSending && current == r.slot() {
				return nil
			}
		case replyGrant:
			if a.Phase == livePaused && current == r.paused() || a.Phase == liveAccepted && current == r {
				return nil
			}
		case replyRunning:
			if a.Phase == liveSent && current == r {
				return nil
			}
		case replyCancelled:
			if a.Phase == liveSending && !a.VMExited && (current == r.offer() || current == r) {
				return nil
			}
		}
		return ErrAuthority
	}) == nil
}

// The full plan is independently supplied and authenticated at each end.
// Only fresh identifiers and checkpoint commitments go in the TLS payload.
type wireReply struct {
	Kind     replyKind
	Session  string
	Slot     string `json:",omitempty"`
	Image    string `json:",omitempty"`
	Decision string `json:",omitempty"`
}

func (wireReply) String() string     { return "[private VM reply]" }
func (r wireReply) GoString() string { return r.String() }

func (k replyKind) encode(r liveReceipt) ([]byte, error) {
	if !k.valid(r) {
		return nil, ErrAuthority
	}
	raw, err := json.Marshal(wireReply{k, r.Session, r.Slot, r.Image, r.Decision})
	if err != nil || len(raw) > replyLimit {
		return nil, ErrAuthority
	}
	return raw, nil
}

func (k replyKind) decode(plan LivePlan, raw []byte) (liveReceipt, error) {
	var msg wireReply
	if len(raw) > replyLimit || json.Unmarshal(raw, &msg) != nil || msg.Kind != k {
		return liveReceipt{}, ErrAuthority
	}
	r := liveReceipt{plan, msg.Session, msg.Slot, msg.Image, msg.Decision}
	exact, err := k.encode(r)
	if err != nil || !bytes.Equal(raw, exact) {
		return liveReceipt{}, ErrAuthority
	}
	return r, nil
}
