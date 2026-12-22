package migration

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// SendLiveData consumes the one local dispatch provided by StartLiveCopy.
// Run in the submitted job after StartLiveCopy releases its lock. A lost
// connection consumes that dispatch even before the first byte is sent.
// A successful transport is no evidence of a native exit or checkpoint.
func (v VMGuard) SendLiveData(ctx context.Context, a LiveApproval, stream LiveStream, paths vmchannel.DataPaths) error {
	if !stream.take() {
		paths.Close()
		return ErrAuthority
	}
	return v.liveData(ctx, a, paths, stream.r, true, [32]byte{}, nil)
}

// ReceiveLiveData requires the original local slot and an independent
// native reservation. The receiving process must stay isolated and
// paused. Recheck that under the ledger lock before a single admission.
// A failed copy retains the hold for explicit reconciliation.
func (v VMGuard) ReceiveLiveData(ctx context.Context, a LiveApproval, slot LiveSlot, native [32]byte, isolated func() error, paths vmchannel.DataPaths) error {
	if native == ([32]byte{}) || isolated == nil {
		paths.Close()
		return ErrAuthority
	}
	return v.liveData(ctx, a, paths, slot.r, false, native, isolated)
}

func (v VMGuard) liveData(ctx context.Context, a LiveApproval, paths vmchannel.DataPaths, r liveReceipt, source bool, native [32]byte, isolated func() error) error {
	b, err := a.binding(ctx, v, source)
	if err != nil || !r.validSlot() || r != r.slot() || r.Plan != a.Plan || paths.Disk.Limit < a.Plan.Bytes {
		paths.Close()
		return ErrAuthority
	}
	// Each end derives limits from its reviewed local order. A peer
	// cannot supply either limit, a socket name or a runtime identity.
	approval, err := json.Marshal(struct {
		Request, Initiator    string
		Slot                  liveReceipt
		StateLimit, DiskLimit uint64
	}{a.Request, a.Initiator, r, paths.State.Limit, paths.Disk.Limit})
	if err != nil {
		paths.Close()
		return ErrAuthority
	}

	// Serialize local observations across the two duplex streams. A
	// transfer never holds the ledger while waiting for socket I/O.
	var mu sync.Mutex
	receiving := false
	b.Current = func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if a.current(ctx) != nil {
			return ErrAuthority
		}
		return v.liveEdit(func(record *authority) error {
			if record.Live.Receipt != r || ctx.Err() != nil {
				return ErrAuthority
			}
			if source {
				if record.Phase != liveSending || record.VMExited || !record.VMAdmitted {
					return ErrAuthority
				}
			} else if receiving {
				if record.Phase != liveReceiving || record.Live.Native != liveDigest(native) {
					return ErrAuthority
				}
			} else if record.Phase != liveIncoming {
				return ErrAuthority
			}
			return nil
		})
	}
	var admit func(context.Context) error
	if !source {
		admit = func(ctx context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			err := v.admitSlot(r, native, func() error {
				if ctx.Err() != nil || isolated() != nil {
					return ErrAuthority
				}
				return ctx.Err()
			})
			receiving = err == nil
			return err
		}
	}
	if b.LiveData(ctx, paths, source, approval, admit) != nil {
		return ErrAuthority
	}
	return nil
}
