package vmguard

import (
	"context"
	"crypto/tls"
	"net"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// Revalidate when the native lock is acquired, including after a wait.
type reviewedExclusion struct {
	native NativeExclusion
	link   stoppedStream
}

func (x reviewedExclusion) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	return x.native.WithStopped(ctx, a, func() error {
		if x.link.check() != nil {
			return ErrTransfer
		}
		return fn()
	})
}

// sendStopped consumes a connected, untrusted stream. It neither fences
// the source nor chooses a target. A previously approved offer and an
// existing source fence are prerequisites. Failure at any point requires
// reconciliation with the ledgers. It is never permission to restart.
func (s StoppedSource) sendStopped(ctx context.Context, wire net.Conn, review stoppedChannel, native NativeExclusion) error {
	return review.exchange(ctx, wire, true, func(c *tls.Conn) error {
		if native == nil || !review.matches(s.intent) || s.ledger.Node != s.intent.Source {
			return ErrTransfer
		}
		expected, err := s.d.offer(s.a, s.intent, review.Offer.Manifest)
		if err != nil || expected != review.Offer {
			return ErrTransfer
		}
		link := stoppedStream{ctx, c, review, s.intent.Destination}
		return s.deliver(link, reviewedExclusion{native, link})
	})
}

func (s StoppedSource) deliver(link stoppedStream, native NativeExclusion) error {
	offer := link.review.Offer
	phase, _, record, err := s.ledger.Inspect(s.intent.Workload)
	if err != nil {
		return ErrTransfer
	}
	switch {
	case phase == "fenced" && record == s.intent:
		sent, e := s.Export(link.ctx, link.peer, native, link.export)
		// The destination must wait for the post-read identity and
		// mutation checks, even after it has verified every byte.
		if e != nil || sent != offer || link.send(exportVerified) != nil {
			return ErrTransfer
		}
	case (phase == "relinquished" || phase == "transferred") && record == offer.Grant:
		// A committed source must never open another export. Only the
		// exact same destination may request delivery of the same grant.
		if link.send(replayGrant) != nil {
			return ErrTransfer
		}
	default:
		return ErrTransfer
	}
	if link.expect(diskPrepared) != nil {
		return ErrTransfer
	}
	grant, err := s.handover(link.ctx, link.peer, native, offer, link.check)
	if err != nil || grant != offer.Grant || link.send(ownerReleased) != nil {
		return ErrTransfer
	}
	if link.expect(ownerAccepted) != nil {
		return ErrTransfer
	}
	err = s.withStopped(link.ctx, link.peer, native, func(guard migration.VMGuard) error {
		if link.check() != nil {
			return ErrTransfer
		}
		return guard.ConfirmActivation(grant)
	})
	if err != nil {
		return ErrTransfer
	}
	return link.send(moveConfirmed)
}

// StoppedTarget is created from an independently reviewed local slot.
// When returning, the old registration and its acknowledged grant must
// still match. No peer message can select the slot or the retained disk.
type StoppedTarget struct {
	Slot   Slot             `json:"-"`
	Ledger migration.Ledger `json:"-"`
	Intent migration.Grant  `json:"-"`
	Prior  *Retained        `json:"-"`
}

func (StoppedTarget) String() string     { return "[private stopped VM destination]" }
func (d StoppedTarget) GoString() string { return d.String() }

func (d StoppedTarget) receiveStopped(ctx context.Context, wire net.Conn, review stoppedChannel, native NativeExclusion) error {
	return review.exchange(ctx, wire, false, func(c *tls.Conn) error {
		if native == nil || !review.matches(d.Intent) || !d.Slot.validOffer(d.Ledger.Node, d.Intent.Source, d.Intent, review.Offer) {
			return ErrTransfer
		}
		link := stoppedStream{ctx, c, review, d.Intent.Source}
		return d.install(link, reviewedExclusion{native, link})
	})
}

func (d StoppedTarget) install(link stoppedStream, native NativeExclusion) error {
	offer := link.review.Offer
	slot := d.Slot
	code, err := link.next()
	if err != nil {
		return ErrTransfer
	}
	var staged Staged
	switch code {
	case copyDisk:
		staged, err = link.receive(slot, d.Ledger.Node, d.Intent)
		if err != nil || link.expect(exportVerified) != nil {
			return ErrTransfer
		}
		if d.Prior == nil {
			_, err = slot.PrepareStopped(link.ctx, d.Ledger, link.peer, d.Intent, staged, native)
		} else {
			_, err = slot.PrepareReturn(link.ctx, d.Ledger, link.peer, d.Intent, staged, native, *d.Prior)
		}
		if err != nil {
			return ErrTransfer
		}
	case replayGrant:
		// Never recreate lost preparation from a grant alone. The previous
		// preparation, independent receipt, layout and bytes must all agree.
		phase, _, record, e := d.Ledger.Inspect(d.Intent.Workload)
		if e != nil || (phase != "prepared" && phase != "owner") || record != offer.Grant {
			return ErrTransfer
		}
		_, staged, err = slot.d.recoverInstalled(link.ctx, slot.a, d.Ledger.Node, link.peer, d.Intent, offer, slot.sys)
		if err != nil || slot.parent.Check(staged.parent) != nil {
			return ErrTransfer
		}
	default:
		return ErrTransfer
	}
	if link.send(diskPrepared) != nil || link.expect(ownerReleased) != nil {
		return ErrTransfer
	}
	if slot.acceptStopped(link.ctx, d.Ledger, link.peer, d.Intent, staged, native, offer.Grant, link.check) != nil {
		return ErrTransfer
	}
	if link.send(ownerAccepted) != nil {
		return ErrTransfer
	}
	return link.expect(moveConfirmed)
}
