package migration

// CommitPause is the destination's point of no cancellation. The immutable
// checkpoint binds the received memory, device state and disk generation.
// Check must observe this exact paused invocation, finished native job,
// protected replica and matching running and next-boot definitions.
func (v VMGuard) CommitPause(slot LiveSlot, native, checkpoint [32]byte, check func() error) (LivePause, error) {
	if native == ([32]byte{}) || checkpoint == ([32]byte{}) || check == nil {
		return LivePause{}, ErrAuthority
	}
	r := slot.r
	r.Image = liveDigest(checkpoint)
	err := v.liveEdit(func(a *authority) error {
		if a.Live.Native != liveDigest(native) || a.Live.Receipt.slot() != slot.r {
			return ErrAuthority
		}
		if a.Phase != liveReceiving && (a.Phase != livePaused || a.Live.Receipt != r) {
			return ErrAuthority
		}
		if check() != nil {
			return ErrAuthority
		}
		a.Live.Receipt = r
		a.Phase = livePaused
		return nil
	})
	if err != nil {
		return LivePause{}, ErrAuthority
	}
	return LivePause{r}, nil
}

// RelinquishLive requires an independently recorded exit of the admitted
// source process. Check must verify final storage and CPU exclusion and
// match the authenticated destination checkpoint. A lost response can
// recover exactly the same durable grant without reissuing a copy.
func (v VMGuard) RelinquishLive(destination string, paused LivePause, checkpoint [32]byte, check func() error) (LiveGrant, error) {
	r := paused.paused
	if check == nil || !r.validPause() || r != r.paused() || destination != r.Plan.Destination || r.Image != liveDigest(checkpoint) {
		return LiveGrant{}, ErrAuthority
	}
	var g liveReceipt
	err := v.liveEdit(func(a *authority) error {
		if a.Phase == liveSent && a.Live.Receipt.paused() == r {
			g = a.Live.Receipt
			return nil
		}
		if a.Phase != liveSending || !a.VMExited || a.Live.Receipt != r.slot() || check() != nil {
			return ErrAuthority
		}
		id, err := nextLiveID()
		if err != nil {
			return err
		}
		g = r
		g.Decision = id
		a.Phase = liveSent
		a.Epoch = r.Plan.Epoch
		a.Transfer = Grant{}
		a.Origin = liveReceipt{}
		a.Live = liveRecord{Receipt: g}
		a.VMRun, a.VMNative = "", ""
		a.VMAdmitted, a.VMExited = false, false
		a.VMImported = false
		return nil
	})
	if err != nil {
		return LiveGrant{}, ErrAuthority
	}
	return LiveGrant{g}, nil
}

// AcceptLive commits ownership while the guest is still paused. It
// confers no ordinary start permission. A grant from another source,
// slot, plan, disk generation or paused invocation cannot be reused.
func (v VMGuard) AcceptLive(source string, grant LiveGrant, native [32]byte, check func() error) error {
	r := grant.granted
	if check == nil || !r.validGrant() || source != r.Plan.Source || native == ([32]byte{}) {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Live.Native != liveDigest(native) || a.Live.Receipt.paused() != r.paused() {
			return ErrAuthority
		}
		if a.Phase != livePaused && (a.Phase != liveAccepted || a.Live.Receipt != r) {
			return ErrAuthority
		}
		if check() != nil {
			return ErrAuthority
		}
		a.Phase = liveAccepted
		a.Live.Receipt = r
		return nil
	})
}

// ResumeLive records the intent before one bounded native resume request.
// The caller must keep all other resume paths excluded. Even an error,
// timeout or crash between edits consumes this attempt. Observe native
// state independently. Never repeat an uncertain resume automatically.
func (v VMGuard) ResumeLive(grant LiveGrant, native [32]byte, stillPaused, resume func() error) error {
	if stillPaused == nil || resume == nil || native == ([32]byte{}) {
		return ErrAuthority
	}
	matches := func(a *authority) bool { return a.Live.Receipt == grant.granted && a.Live.Native == liveDigest(native) }
	if err := v.liveEdit(func(a *authority) error {
		if a.Phase != liveAccepted || !matches(a) || stillPaused() != nil {
			return ErrAuthority
		}
		a.Phase = liveResuming
		return nil
	}); err != nil {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Phase != liveResuming || !matches(a) || stillPaused() != nil || resume() != nil {
			return ErrAuthority
		}
		return nil
	})
}

// VerifyLiveRunning reconciles even a lost native reply. It must prove
// that the same receiver is now running, is the only disk writer and
// carries the expected guest state. Retain an admitted reservation so
// the normal kernel-exit and stopped checks also apply after a move.
func (v VMGuard) VerifyLiveRunning(grant LiveGrant, native [32]byte, running func() error) (LiveRunning, error) {
	r := grant.granted
	if running == nil || !r.validGrant() || native == ([32]byte{}) {
		return LiveRunning{}, ErrAuthority
	}
	key := liveDigest(native)
	err := v.liveEdit(func(a *authority) error {
		if a.Phase == "owner" && a.Origin == r && a.VMImported && a.VMNative == key && a.VMAdmitted && !a.VMExited {
			if running() != nil {
				return ErrAuthority
			}
			return nil
		}
		if a.Phase != liveResuming || a.Live.Receipt != r || a.Live.Native != key || running() != nil {
			return ErrAuthority
		}
		attempt, err := nextLiveID()
		if err != nil {
			return err
		}
		a.Phase = "owner"
		a.Origin = r
		a.Live = liveRecord{}
		a.VMRun = attempt
		a.VMImported = true
		a.VMNative = key
		a.VMAdmitted = true
		return nil
	})
	if err != nil {
		return LiveRunning{}, ErrAuthority
	}
	return LiveRunning{r}, nil
}

// ConfirmLive records the authenticated arrival on the retained source.
// The old guest and disk remain fenced, including after acknowledgement.
func (v VMGuard) ConfirmLive(destination string, running LiveRunning) error {
	if running.active.Plan.Destination != destination {
		return ErrAuthority
	}
	return v.liveEdit(func(a *authority) error {
		if a.Phase != liveSent || a.Live.Receipt != running.active {
			return ErrAuthority
		}
		a.Live.Confirmed = true
		return nil
	})
}
