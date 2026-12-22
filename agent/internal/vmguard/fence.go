package vmguard

import (
	"context"
	"crypto/tls"
	"io"
	"net"

	"golang.org/x/sys/unix"
)

// StoppedFence is a separate, single-use local decision to deny new starts.
// Its authenticated stream cannot carry a disk, an order or a start request.
type StoppedFence struct {
	agreement StoppedAgreement
	principal string
	active    func() bool
}

func (StoppedFence) String() string     { return "[private stopped VM fence]" }
func (f StoppedFence) GoString() string { return f.String() }

// PlanFence is for a fresh local administrator action on each host. Both
// must already hold the same proposal. Only authorize may contact MOS.
// active must check the pinned session locally without taking ledger locks.
func (c *StoppedCatalog) PlanFence(ctx context.Context, state, principal string, p StoppedProposal, native NativeExclusion,
	authorize func(context.Context, StoppedProposal) error, active func() bool) (StoppedFence, error) {
	var none StoppedFence
	if active == nil || ctx.Err() != nil || !active() {
		return none, ErrTransfer
	}
	a, err := c.agreement(ctx, state, p, native, authorize)
	if err != nil {
		return none, ErrTransfer
	}
	f := StoppedFence{a, principal, active}
	if f.inspect(ctx, false) != nil {
		return none, ErrTransfer
	}
	return f, nil
}

func (f StoppedFence) current(ctx context.Context) error {
	a := f.agreement
	if ctx.Err() != nil || !f.active() {
		return ErrTransfer
	}
	got, err := a.catalog.ApprovedProposal(ctx, a.binding.StateDir, a.proposal.Request, f.principal)
	if err != nil || got != a.proposal || !f.active() || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

// Never wait on a peer or MOS with the native writer, directory or ledger
// lock held. Reopen the slot on each pass. Available space is an observation,
// so the eventual staging operation must still check it independently.
func (f StoppedFence) inspect(ctx context.Context, commit bool) error {
	a := f.agreement
	c := a.catalog
	if a.binding.Check(ctx, a.binding.Access.NodeID) != nil || f.current(ctx) != nil || commit && !a.local.endpoint.sending {
		return ErrTransfer
	}
	calls := 0
	completed := false
	err := a.native.WithStopped(ctx, c.locations[a.proposal.Intent.Workload].Approval, func() error {
		calls++
		if calls != 1 || f.current(ctx) != nil {
			return ErrTransfer
		}
		v, err := c.system.openVault(c.layout, c.base)
		if err != nil {
			return ErrTransfer
		}
		defer v.dir.Close()
		if a.local.canPropose(v) != nil {
			return ErrTransfer
		}
		if !a.local.endpoint.sending {
			slot := a.local.target.Slot
			dir, err := slot.holdDirectory()
			if err != nil {
				return ErrTransfer
			}
			defer dir.Close()
			if !slot.vacant(dir) || !capacity(dir, slot.a.Bytes) {
				return ErrTransfer
			}
		}
		if commit {
			// Serialize just the local decision with withdrawal. A withdrawal
			// that wins this lock takes precedence over a delayed worker.
			if unix.Flock(int(v.dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
				return ErrTransfer
			}
			guard, err := a.local.source.guardAt(v)
			if err != nil {
				return ErrTransfer
			}
			// Reject an open writer before changing ownership state.
			// The later measurement and export take independent leases.
			lease, err := a.local.source.lockDisk(ctx)
			if err != nil {
				return ErrTransfer
			}
			defer lease.close()
			check := func() error {
				if f.current(ctx) != nil || !lease.current() {
					return ErrTransfer
				}
				return nil
			}
			if guard.FenceInactive(a.proposal.Intent, check) != nil || !lease.current() {
				return ErrTransfer
			}
		}
		if f.current(ctx) != nil {
			return ErrTransfer
		}
		completed = true
		return nil
	})
	if err != nil || calls != 1 || !completed || a.binding.Check(ctx, a.binding.Access.NodeID) != nil || f.current(ctx) != nil {
		return ErrTransfer
	}
	return nil
}

// Fence exchanges three fixed receipts inside a channel bound to the
// exact request, initiator, intent, portable layout and size. A readiness
// receipt is valid only on this connection. Losing either final receipt
// leaves the source fenced. Retry the identical decision after fresh checks.
func (f StoppedFence) Fence(ctx context.Context, wire net.Conn) error {
	a := f.agreement
	common, err := a.consume(ctx, wire)
	if err != nil {
		return ErrTransfer
	}
	source := a.local.endpoint.sending
	err = a.binding.Fence(ctx, wire, source, common, func(conn *tls.Conn) error {
		send := func(b byte) bool {
			n, err := conn.Write([]byte{b})
			return n == 1 && err == nil
		}
		expect := func(b byte) bool {
			var reply [1]byte
			_, err := io.ReadFull(conn, reply[:])
			return err == nil && reply[0] == b
		}
		const ready, fenced, confirmed = 1, 2, 3
		if source {
			if !expect(ready) || f.inspect(ctx, true) != nil || !send(fenced) || !expect(confirmed) {
				return ErrTransfer
			}
		} else if f.inspect(ctx, false) != nil || !send(ready) || !expect(fenced) ||
			f.inspect(ctx, false) != nil || !send(confirmed) {
			return ErrTransfer
		}
		return nil
	})
	if err != nil || a.ready(ctx) != nil || f.current(ctx) != nil {
		return ErrTransfer
	}
	return nil
}
