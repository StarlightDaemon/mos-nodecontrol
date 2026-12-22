package migration

import "context"

// CheckSendSockets and CheckReceiveSockets are preliminary local checks
// before exposing any native socket names. Neither consumes an admission
// nor grants permission to exchange data. The transport checks again.
func (v VMGuard) CheckSendSockets(ctx context.Context, a LiveApproval, stream LiveStream) error {
	if stream.used == nil || stream.used.Load() {
		return ErrAuthority
	}
	if err := v.checkSockets(ctx, a, stream.r, true); err != nil || stream.used.Load() {
		return ErrAuthority
	}
	return nil
}

func (v VMGuard) CheckReceiveSockets(ctx context.Context, a LiveApproval, slot LiveSlot) error {
	return v.checkSockets(ctx, a, slot.r, false)
}

func (v VMGuard) checkSockets(ctx context.Context, a LiveApproval, r liveReceipt, source bool) error {
	b, err := a.binding(ctx, v, source)
	if err != nil || !r.validSlot() || r != r.slot() || r.Plan != a.Plan || b.Check(ctx, a.Peer.NodeID) != nil {
		return ErrAuthority
	}
	if err := v.liveEdit(func(record *authority) error {
		if record.Live.Receipt != r || ctx.Err() != nil {
			return ErrAuthority
		}
		if source {
			if record.Phase != liveSending || record.VMExited || !record.VMAdmitted {
				return ErrAuthority
			}
		} else if record.Phase != liveIncoming {
			return ErrAuthority
		}
		return nil
	}); err != nil {
		return ErrAuthority
	}
	return nil
}
