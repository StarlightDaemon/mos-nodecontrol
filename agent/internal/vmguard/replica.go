package vmguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

// LiveDisk is independently selected on the receiving system. It is
// never a path suggested by a peer. Both the new file and any previous
// disk stay protected by local native writer exclusion.
type LiveDisk struct {
	Definition   Definition   `json:"-"`
	Approval     Approval     `json:"-"`
	Registration Registration `json:"-"`
}

func (LiveDisk) String() string     { return "[local live VM disk]" }
func (d LiveDisk) GoString() string { return d.String() }

// LiveLayout identifies the portable definition without the selected
// host's disk or bridge names. The actual map needs separate review.
func (d Definition) LiveLayout(a Approval) ([32]byte, error) {
	if d.HostCPU() || !d.approved(a) || d.portable == ([32]byte{}) {
		return [32]byte{}, ErrRegistration
	}
	return d.portable, nil
}

// Refuse a nonempty or ambiguous replica. SEEK_DATA must report that the
// entire file is a hole. This is only a protection against overwriting
// existing data. Never skip copying zeroes based on this observation.
func vacantReplica(f *os.File) bool {
	_, err := unix.Seek(int(f.Fd()), 0, unix.SEEK_DATA)
	return errors.Is(err, unix.ENXIO)
}

func (d LiveDisk) pinReplica(sys localSystem, plan migration.LivePlan, l migration.Ledger) (*os.File, migration.VMGuard, error) {
	layout, err := d.Definition.LiveLayout(d.Approval)
	if err != nil || layout != plan.Layout || d.Approval.Bytes != plan.Bytes || !plan.MatchesStorage(false, d.Approval.Encrypted) {
		return nil, migration.VMGuard{}, ErrRegistration
	}
	var file *os.File
	current, err := sys.observe(d.Definition, d.Approval, false, &file)
	if err != nil {
		return nil, migration.VMGuard{}, ErrRegistration
	}
	g, err := d.Registration.Guard(l, plan.Workload, current)
	if err != nil || unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		file.Close()
		return nil, migration.VMGuard{}, ErrRegistration
	}
	return file, g, nil
}

func (d LiveDisk) recheckReplica(sys localSystem, f *os.File) bool {
	var fresh *os.File
	now, err := sys.observe(d.Definition, d.Approval, false, &fresh)
	if err != nil {
		return false
	}
	defer fresh.Close()
	a, ea := f.Stat()
	b, eb := fresh.Stat()
	return ea == nil && eb == nil && os.SameFile(a, b) && d.Registration.Check(now) == nil
}

func (d LiveDisk) separateFrom(old LiveDisk) bool {
	a, b := d.Approval, old.Approval
	return a.Name == b.Name && a.UUID == b.UUID && a.Bridge == b.Bridge && a.Bytes == b.Bytes && a.RuntimeUID == b.RuntimeUID &&
		a.Pool == b.Pool && a.Encrypted == b.Encrypted && a.Protected == b.Protected && a.RelativeDisk != b.RelativeDisk &&
		filepath.Dir(a.RelativeDisk) == filepath.Dir(b.RelativeDisk) && d.Registration != old.Registration
}

// ReserveReplica never opens a source disk or writes guest data. Native
// exclusion covers all writers for this local guest, including a retained
// disk. The advisory lock is only additional coordination with our tools.
func (d LiveDisk) ReserveReplica(ctx context.Context, l migration.Ledger, source string, offer migration.LiveOffer, plan migration.LivePlan, native NativeExclusion, old *LiveDisk, previous migration.LiveRunning) (migration.LiveSlot, error) {
	sys, err := trustedSystem(d.Approval)
	if err != nil {
		return migration.LiveSlot{}, ErrRegistration
	}
	return d.reserveReplica(ctx, sys, l, source, offer, plan, native, old, previous)
}

func (d LiveDisk) reserveReplica(ctx context.Context, sys localSystem, l migration.Ledger, source string, offer migration.LiveOffer, plan migration.LivePlan, native NativeExclusion, old *LiveDisk, previous migration.LiveRunning) (migration.LiveSlot, error) {
	var zero migration.LiveSlot
	if ctx.Err() != nil || native == nil || l.Node != plan.Destination || source != plan.Source ||
		!plan.MatchesStorage(false, d.Approval.Encrypted) ||
		(old == nil) != (plan.Previous == "") || (old == nil) != (previous == (migration.LiveRunning{})) ||
		old != nil && (!d.separateFrom(*old) || previous.Previous() != plan.Previous) {
		return zero, ErrRegistration
	}
	var slot migration.LiveSlot
	called := false
	err := native.WithStopped(ctx, d.Approval, func() error {
		if called || ctx.Err() != nil {
			return ErrRegistration
		}
		called = true
		file, target, e := d.pinReplica(sys, plan, l)
		if e != nil {
			return ErrRegistration
		}
		defer file.Close()
		var retained *os.File
		var prior migration.VMGuard
		if old != nil {
			retained, prior, e = old.pinReplica(sys, plan, l)
			if e != nil {
				return ErrRegistration
			}
			defer retained.Close()
			a, ea := file.Stat()
			b, eb := retained.Stat()
			if ea != nil || eb != nil || os.SameFile(a, b) {
				return ErrRegistration
			}
		}
		check := func() error {
			if ctx.Err() != nil || !vacantReplica(file) || !d.recheckReplica(sys, file) ||
				old != nil && !old.recheckReplica(sys, retained) || !vacantReplica(file) || ctx.Err() != nil {
				return ErrRegistration
			}
			return nil
		}
		if old == nil {
			slot, e = target.ReserveLive(source, offer, plan, check)
		} else {
			slot, e = target.ReserveLiveReturn(prior, previous, source, offer, plan, check)
		}
		return e
	})
	if err != nil || !called || slot == zero || ctx.Err() != nil {
		return zero, ErrRegistration
	}
	return slot, nil
}
