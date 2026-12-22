package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// LiveReceiver uses a single locally selected registration. The empty
// disk already exists and must be different from any retained source.
// Measuring the disk never adds it to the launch catalog.
type LiveReceiver struct {
	host     launchHost
	layout   catalog
	disk     LiveDisk
	old      *LiveDisk
	previous migration.LiveRunning
	native   NativeExclusion
	qualify  LiveQualification
}

func (LiveReceiver) String() string     { return "[local live VM replica]" }
func (r LiveReceiver) GoString() string { return r.String() }

func NewLiveReceiver(l migration.Ledger, workload string, gid uint32, disk LiveDisk, old *LiveDisk,
	previous migration.LiveRunning, native NativeExclusion, qualify LiveQualification) (LiveReceiver, error) {
	h, err := localLaunchHost()
	if err != nil {
		return LiveReceiver{}, ErrTransfer
	}
	return h.liveReceiver(l, workload, gid, disk, old, previous, native, qualify)
}

func (h launchHost) liveReceiver(l migration.Ledger, workload string, gid uint32, disk LiveDisk, old *LiveDisk,
	previous migration.LiveRunning, native NativeExclusion, qualify LiveQualification) (LiveReceiver, error) {
	var none LiveReceiver
	a := disk.Approval
	shape, err := disk.Definition.LiveLayout(a)
	if err != nil || native == nil || qualify == nil || !filepath.IsAbs(h.pools) || filepath.Clean(h.pools) != h.pools ||
		filepath.Dir(a.Pool) != h.pools || a.Bridge != "" || (old == nil) != (previous == (migration.LiveRunning{})) {
		return none, ErrTransfer
	}
	if old != nil {
		frozen := *old
		old = &frozen
		prior, err := frozen.Definition.LiveLayout(frozen.Approval)
		if err != nil || shape != prior || !disk.separateFrom(frozen) || previous.Previous() == "" {
			return none, ErrTransfer
		}
	}
	guests := map[string]LaunchGuest{a.Name: {workload, a, disk.Registration}}
	c, err := layoutAt(h.boot, h.pools, l, gid, guests)
	if err != nil {
		return none, ErrTransfer
	}
	v, err := h.system.openVault(c, h.pools)
	if err != nil {
		return none, ErrTransfer
	}
	defer v.dir.Close()
	c.Authority = v.pin
	return LiveReceiver{h, c, disk, old, previous, native, qualify}, nil
}

type incomingStep func(migration.VMGuard, migration.VMGuard, [32]byte, func() error) error

func (r LiveReceiver) observe(ctx context.Context, p migration.LiveProposal, step incomingStep) error {
	c := r.layout
	if !c.valid() || len(c.Guests) != 1 || c.Guests[0].Workload != p.Intent.Workload ||
		c.Node != p.Intent.Destination || step == nil {
		return ErrTransfer
	}
	evidence, err := r.qualify.evidence(ctx, p, false)
	if err != nil {
		return ErrTransfer
	}
	v, err := r.host.system.openVault(c, r.host.pools)
	if err != nil {
		return ErrTransfer
	}
	defer v.dir.Close()
	l := migration.Ledger{Node: c.Node, Dir: v.path()}
	raw, _ := json.Marshal(struct {
		Protocol, Boot, Authority string
		GID                       uint32
		Evidence                  [32]byte
	}{"nodecontrol/incoming-vm/1", c.Boot, c.Authority, c.RuntimeGID, evidence})
	check := func() error {
		now, err := r.qualify.evidence(ctx, p, false)
		if err != nil || now != evidence {
			return ErrTransfer
		}
		fresh, err := r.host.system.openVault(c, r.host.pools)
		if err != nil {
			return ErrTransfer
		}
		defer fresh.dir.Close()
		if !sameOpenFile(v.dir, fresh.dir) || ctx.Err() != nil {
			return ErrTransfer
		}
		return nil
	}
	err = r.disk.withReplica(ctx, r.host.system, l, p.Intent, r.native, r.old, r.previous,
		func(target, prior migration.VMGuard, diskCheck func() error) error {
			ready := func() error {
				if check() != nil || diskCheck() != nil {
					return ErrTransfer
				}
				return nil
			}
			if ready() != nil || step(target, prior, sha256.Sum256(raw), ready) != nil || ready() != nil {
				return ErrTransfer
			}
			return nil
		})
	if err != nil || check() != nil {
		return ErrTransfer
	}
	return nil
}

func (r LiveReceiver) Measure(ctx context.Context, p migration.LiveProposal) ([32]byte, error) {
	var value [32]byte
	err := r.observe(ctx, p, func(target, old migration.VMGuard, host [32]byte, check func() error) error {
		var err error
		value, err = target.MeasureLiveReplica(p, host, old, r.previous, check)
		return err
	})
	if err != nil {
		return [32]byte{}, ErrTransfer
	}
	return value, nil
}

// Reserve rechecks the same local selection under native exclusion. An
// uncertain result leaves the original ledger in charge of reconciliation.
func (r LiveReceiver) Reserve(ctx context.Context, source string, offer migration.LiveOffer, order migration.LiveOrder,
	approved migration.LivePlan) (migration.LiveSlot, error) {
	var slot migration.LiveSlot
	err := r.observe(ctx, order.Proposal, func(target, old migration.VMGuard, host [32]byte, check func() error) error {
		var err error
		slot, err = target.ReserveReviewed(source, offer, order, approved, host, old, r.previous, check)
		return err
	})
	if err != nil {
		return migration.LiveSlot{}, ErrTransfer
	}
	return slot, nil
}
