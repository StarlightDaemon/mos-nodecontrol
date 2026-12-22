package vmguard

import (
	"context"
	"encoding/hex"
	"io"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
)

// Each step is local. Native locks may wait, so recheck the administrator
// and both link grants inside the lock and on release.
func (a StoppedAgreement) localStep(ctx context.Context, step func() error) error {
	loc := a.catalog.locations[a.proposal.Intent.Workload]
	called, done := false, false
	err := a.native.WithStopped(ctx, loc.Approval, func() error {
		if called {
			done = false
			return ErrTransfer
		}
		called = true
		if a.ready(ctx) != nil || step() != nil {
			return ErrTransfer
		}
		done = true
		return nil
	})
	if err != nil || !done || a.ready(ctx) != nil {
		return ErrTransfer
	}
	return nil
}

func (s StoppedSource) measureStamp() (stamp, error) {
	var f *os.File
	current, err := s.sys.observe(s.d, s.a, false, &f)
	if err != nil {
		return stamp{}, ErrTransfer
	}
	defer f.Close()
	if s.approved.Check(current) != nil {
		return stamp{}, ErrTransfer
	}
	return diskStamp(f, s.a.Bytes)
}

// Read under native and ledger exclusion. Capture the file identity and
// change times through the exchange without hashing a large image twice.
// Export and handover each verify the actual bytes again independently.
func (a StoppedAgreement) measure(ctx context.Context, o *StoppedOrder) (stamp, error) {
	s := a.local.source
	c := a.catalog
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return stamp{}, ErrTransfer
	}
	defer v.dir.Close()
	s.ledger.Dir = v.path()
	current, err := s.d.inspect(s.a, s.sys)
	if err != nil {
		return stamp{}, ErrTransfer
	}
	guard, err := s.approved.Guard(s.ledger, s.intent.Workload, current)
	if err != nil {
		return stamp{}, ErrTransfer
	}
	var before stamp
	err = guard.WithFenced(s.intent, func() error {
		var err error
		before, err = s.measureStamp()
		if err != nil {
			return ErrTransfer
		}
		o.Offer, err = s.readFenced(ctx, nil)
		if err != nil {
			return ErrTransfer
		}
		after, err := s.measureStamp()
		if err != nil || after != before {
			return ErrTransfer
		}
		o.From, err = s.Placement(o.Offer)
		return err
	})
	return before, err
}

// Only 32-byte values travel in the authenticated stream. The source
// supplies the disk checksum and local placement. The destination replies
// with its placement and the order it independently reconstructed. Each
// endpoint then acknowledges its own durable publication of the same order.
func putMeasure(w io.Writer, v [32]byte) bool {
	n, err := w.Write(v[:])
	return err == nil && n == len(v)
}

func getMeasure(r io.Reader, v *[32]byte) bool {
	_, err := io.ReadFull(r, v[:])
	return err == nil && *v != ([32]byte{})
}

func (a StoppedAgreement) proposeSource(ctx context.Context, conn io.ReadWriter, o *StoppedOrder) error {
	var before stamp
	err := a.localStep(ctx, func() error {
		var err error
		before, err = a.measure(ctx, o)
		return err
	})
	if err != nil {
		return ErrTransfer
	}
	checksum, ok := digest32(o.Offer.Manifest.SHA256)
	var response [32]byte
	if !ok || !putMeasure(conn, checksum) || !putMeasure(conn, o.From) || !getMeasure(conn, &o.To) ||
		!getMeasure(conn, &response) || o.digest() != response {
		return ErrTransfer
	}
	err = a.localStep(ctx, func() error {
		current, err := a.local.source.measureStamp()
		if err != nil || current != before {
			return ErrTransfer
		}
		return a.catalog.remember(ctx, *o)
	})
	var receipt [32]byte
	if err != nil || !putMeasure(conn, response) || !getMeasure(conn, &receipt) || receipt != response {
		return ErrTransfer
	}
	return nil
}

func (a StoppedAgreement) proposeDestination(ctx context.Context, conn io.ReadWriter, o *StoppedOrder) error {
	var checksum [32]byte
	if !getMeasure(conn, &checksum) || !getMeasure(conn, &o.From) {
		return ErrTransfer
	}
	t := a.local.target
	slot := t.Slot
	err := a.localStep(ctx, func() error {
		m := artifact.Manifest{Length: int64(slot.a.Bytes), SHA256: hex.EncodeToString(checksum[:])}
		var err error
		o.Offer, err = slot.d.offer(slot.a, t.Intent, m)
		if err != nil {
			return ErrTransfer
		}
		o.To, err = t.Placement(o.Offer)
		if err != nil || o.To == o.From {
			return ErrTransfer
		}
		return nil
	})
	if err != nil {
		return ErrTransfer
	}
	digest := o.digest()
	var receipt [32]byte
	if !putMeasure(conn, o.To) || !putMeasure(conn, digest) || !getMeasure(conn, &receipt) || receipt != digest {
		return ErrTransfer
	}
	if a.localStep(ctx, func() error { return a.catalog.remember(ctx, *o) }) != nil || !putMeasure(conn, digest) {
		return ErrTransfer
	}
	return nil
}
