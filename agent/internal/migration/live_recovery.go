package migration

// LiveRecovery is local to a trusted reconciliation worker. Return the
// already durable reply for a lost acknowledgement. Never reconstruct a
// dispatch token or infer that a job, pause or resume actually happened.
type LiveRecovery struct {
	Phase                                     string
	SourceExited, DispatchRecorded, Confirmed bool
	SourceKept                                bool
	Offer                                     LiveOffer        `json:"-"`
	Slot                                      LiveSlot         `json:"-"`
	Pause                                     LivePause        `json:"-"`
	Grant                                     LiveGrant        `json:"-"`
	Running                                   LiveRunning      `json:"-"`
	Cancellation                              LiveCancellation `json:"-"`
}

func (LiveRecovery) String() string     { return "[local VM reconciliation]" }
func (r LiveRecovery) GoString() string { return r.String() }

func (v VMGuard) RecoverLive(approved LivePlan) (LiveRecovery, error) {
	if !approved.valid() || approved.Workload != v.id {
		return LiveRecovery{}, ErrAuthority
	}
	var s LiveRecovery
	err := v.liveEdit(func(a *authority) error {
		s.Phase = a.Phase
		if a.Phase == "owner" && a.Live.Declined && a.Live.Receipt.Plan == approved {
			s.Cancellation = LiveCancellation{a.Live.Receipt}
			s.SourceExited = a.VMExited
			s.SourceKept = !a.VMExited
			return nil
		}
		if a.Phase == "owner" && a.Origin.Plan == approved && a.VMImported && !a.VMExited {
			s.Running = LiveRunning{a.Origin}
			return nil
		}
		r := a.Live.Receipt
		if r.Plan != approved {
			return ErrAuthority
		}
		switch a.Phase {
		case liveSending:
			s.Offer = LiveOffer{r.offer()}
			s.SourceExited = a.VMExited
			s.DispatchRecorded = r.Slot != ""
		case liveIncoming, liveReceiving:
			s.Slot = LiveSlot{r}
		case liveCancelled:
			s.Cancellation = LiveCancellation{r}
		case livePaused:
			s.Pause = LivePause{r}
		case liveSent:
			s.Grant = LiveGrant{r}
			s.Confirmed = a.Live.Confirmed
		case liveAccepted, liveResuming:
			s.Grant = LiveGrant{r}
		default:
			return ErrAuthority
		}
		return nil
	})
	if err != nil {
		return LiveRecovery{}, ErrAuthority
	}
	return s, nil
}
