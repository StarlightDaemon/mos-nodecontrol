package migration

func (watch VMWatch) canOffer(a *authority, plan LivePlan) bool {
	return plan.Workload == watch.guard.id && plan.Source == watch.guard.ledger.Node &&
		watch.run != (VMRun{}) && a.Phase == "owner" && a.run() == watch.run &&
		a.VMAdmitted && !a.VMExited && a.VMNative == watch.binding &&
		plan.Epoch-1 == a.Epoch && a.returnPlan(plan)
}

// OfferLive begins under the running source's native reservation.
// Check must verify the still-live handle, approved plan and independent
// controls against restart, resume, disk changes and external writers.
// It is a bounded read under the lock, never a native migration call.
func (watch VMWatch) OfferLive(plan LivePlan, check func() error) (LiveOffer, error) {
	v := watch.guard
	if check == nil || !plan.valid() || plan.Workload != v.id || plan.Source != v.ledger.Node || watch.run == (VMRun{}) {
		return LiveOffer{}, ErrAuthority
	}
	var r liveReceipt
	err := v.liveEdit(func(a *authority) error {
		if !watch.canOffer(a, plan) || check() != nil {
			return ErrAuthority
		}
		id, err := nextLiveID()
		if err != nil {
			return err
		}
		r = liveReceipt{Plan: plan, Session: id}
		a.Phase = liveSending
		a.Live = liveRecord{Receipt: r, Watch: a.VMRevision}
		return nil
	})
	if err != nil {
		return LiveOffer{}, ErrAuthority
	}
	return LiveOffer{r}, nil
}

// ReserveLive binds the destination's own local approval to a protected,
// inert replica. The caller must hold ordinary start and resume exclusion.
// No peer can provide a local registration or waive the approved plan.
func (v VMGuard) ReserveLive(source string, offer LiveOffer, approved LivePlan, isolated func() error) (LiveSlot, error) {
	return v.reserveLive(source, offer, approved, nil, nil, isolated)
}

func (v VMGuard) replicaWriter(prior *priorLive) writer {
	w := v.writer()
	w.try = true
	w.enroll = prior == nil
	w.liveReturn = prior
	return w
}

func (a authority) canReserve(plan LivePlan, prior *priorLive) bool {
	return a.Epoch == 0 && prior == nil || prior != nil && a.Phase == liveSent ||
		a.Phase == liveCancelled && a.Epoch == plan.Epoch && a.Live.Prior == prior.digest() &&
			a.Live.Receipt.Plan.Previous == plan.Previous && a.Live.Receipt.Plan.Source == plan.Source &&
			a.Live.Receipt.Plan.recordVersion() == plan.recordVersion()
}

func (v VMGuard) reserveLive(source string, offer LiveOffer, approved LivePlan, prior *priorLive, review func(*authority) bool, isolated func() error) (LiveSlot, error) {
	r, err := v.decideReplica(source, offer, approved, prior, review, isolated, liveIncoming)
	return LiveSlot{r}, err
}

// A decline creates only a durable cancellation. The generated reply ID
// is never published as a slot and the guest cannot enter liveIncoming.
func (v VMGuard) decideReplica(source string, offer LiveOffer, approved LivePlan, prior *priorLive, review func(*authority) bool, isolated func() error, phase string) (liveReceipt, error) {
	r := offer.offered
	if (phase != liveIncoming && (phase != liveCancelled || review == nil)) || isolated == nil || !r.validOffer() || r != r.offer() || approved != r.Plan || source != approved.Source ||
		(approved.Previous == "") != (prior == nil) ||
		v.ledger.Node != approved.Destination || v.id != approved.Workload {
		return liveReceipt{}, ErrAuthority
	}
	w := v.replicaWriter(prior)
	var slot liveReceipt
	err := w.edit(v.id, func(a *authority) error {
		if review == nil && a.Phase == liveIncoming && a.Live.Receipt.offer() == r {
			if isolated() != nil {
				return ErrAuthority
			}
			slot = a.Live.Receipt
			return nil
		}
		if !a.canReserve(approved, prior) || a.Phase == liveCancelled && a.Live.Receipt.Session == r.Session ||
			review != nil && !review(a) {
			return ErrAuthority
		}
		if isolated() != nil {
			return ErrAuthority
		}
		id, err := nextLiveID()
		if err != nil {
			return err
		}
		slot = r
		slot.Slot = id
		a.Epoch = approved.Epoch
		a.Phase = phase
		a.Live = liveRecord{Receipt: slot, Prior: prior.digest()}
		return nil
	})
	if err != nil {
		return liveReceipt{}, ErrAuthority
	}
	return slot, nil
}

// StartLiveCopy consumes the source's one dispatch before invoking the
// native engine. Start must only submit a bounded request, never wait
// for completion. Check again under exclusion at the point of dispatch.
// A retry after an uncertain submission may only inspect or reconcile.
// The engine must recheck exclusion when it uses the exact destination
// slot. A cancelled slot can no longer receive or run.
func (v VMGuard) StartLiveCopy(destination string, slot LiveSlot, check func() error, start func(LiveStream) error) error {
	r := slot.r
	if check == nil || start == nil || !r.validSlot() || r != r.slot() || destination != r.Plan.Destination {
		return ErrAuthority
	}
	if err := v.liveEdit(func(a *authority) error {
		if a.Phase != liveSending || a.Live.Receipt != r.offer() || a.VMExited || check() != nil {
			return ErrAuthority
		}
		a.Live.Receipt = r
		return nil
	}); err != nil {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Phase != liveSending || a.Live.Receipt != r || a.VMExited || check() != nil || start(newLiveStream(r)) != nil {
			return ErrAuthority
		}
		return nil
	})
}

// AdmitIncoming consumes the one permitted receiver launch. Bind its
// exact boot, daemon and active ID before native preparation completes.
// Admission must keep the guest paused and isolate the replica.
func (v VMGuard) AdmitIncoming(source string, stream LiveStream, native [32]byte, check func() error) error {
	if !stream.take() || stream.r.Plan.Source != source {
		return ErrAuthority
	}
	return v.admitSlot(stream.r, native, check)
}

func (v VMGuard) admitSlot(r liveReceipt, native [32]byte, check func() error) error {
	if check == nil || !r.validSlot() || r != r.slot() || native == ([32]byte{}) {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Phase != liveIncoming || a.Live.Receipt != r || check() != nil {
			return ErrAuthority
		}
		a.Live.Native = liveDigest(native)
		a.Phase = liveReceiving
		return nil
	})
}

// CancelIncoming is available only before a paused readiness receipt.
// Verify the job and receiver are gone and the slot can never execute.
// Once ready, the destination cannot know whether the source committed.
func (v VMGuard) CancelIncoming(slot LiveSlot, gone func() error) (LiveCancellation, error) {
	return v.cancelIncoming(slot, [32]byte{}, nil, gone)
}

// After native admission even an apparently absent receiver can still
// start. Require independent process exit for the recorded invocation.
func (v VMGuard) CancelReceiver(slot LiveSlot, native [32]byte, exited, gone func() error) (LiveCancellation, error) {
	if native == ([32]byte{}) || exited == nil {
		return LiveCancellation{}, ErrAuthority
	}
	return v.cancelIncoming(slot, native, exited, gone)
}

func (v VMGuard) cancelIncoming(slot LiveSlot, native [32]byte, exited, gone func() error) (LiveCancellation, error) {
	if gone == nil {
		return LiveCancellation{}, ErrAuthority
	}
	err := v.liveEdit(func(a *authority) error {
		if a.Live.Receipt != slot.r {
			return ErrAuthority
		}
		switch a.Phase {
		case liveIncoming, liveCancelled:
			if exited != nil {
				return ErrAuthority
			}
		case liveReceiving:
			if exited == nil || a.Live.Native != liveDigest(native) || exited() != nil {
				return ErrAuthority
			}
		default:
			return ErrAuthority
		}
		if gone() != nil {
			return ErrAuthority
		}
		a.Live.Native = ""
		a.Phase = liveCancelled
		return nil
	})
	if err != nil {
		return LiveCancellation{}, ErrAuthority
	}
	return LiveCancellation{slot.r}, nil
}

// CancelSending retains the original process. No start, resume or cold
// fallback is performed. An exited or unverified source remains blocked.
func (v VMGuard) CancelSending(destination string, ack LiveCancellation, originalRunning func() error) error {
	if originalRunning == nil {
		return ErrAuthority
	}
	return v.cancelSending(destination, ack, false, func(*authority) error { return originalRunning() })
}

func (v VMGuard) cancelSending(destination string, ack LiveCancellation, reviewed bool, originalRunning func(*authority) error) error {
	r := ack.cancelled
	if originalRunning == nil || !r.validSlot() || r != r.slot() || destination != r.Plan.Destination {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Phase != liveSending || a.VMExited || (a.Live.Receipt != r && a.Live.Receipt != r.offer()) || originalRunning(a) != nil {
			return ErrAuthority
		}
		a.Phase = "owner"
		if reviewed {
			a.Live = liveRecord{Watch: a.Live.Watch, Receipt: r, Declined: true}
		} else {
			a.Live = liveRecord{}
		}
		return nil
	})
}
