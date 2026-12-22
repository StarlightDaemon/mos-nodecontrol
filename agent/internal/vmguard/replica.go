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

// Hold independent exclusion, both file locks and read leases only during
// the local check. Never wait for a peer or dispatch a writer here.
type replicaStep func(target, prior migration.VMGuard, check func() error) error

func (d LiveDisk) withReplica(ctx context.Context, sys localSystem, l migration.Ledger, plan migration.LivePlan,
	native NativeExclusion, old *LiveDisk, previous migration.LiveRunning, step replicaStep) error {
	if ctx.Err() != nil || native == nil || step == nil || l.Node != plan.Destination ||
		!plan.MatchesStorage(false, d.Approval.Encrypted) ||
		(old == nil) != (plan.Previous == "") || (old == nil) != (previous == (migration.LiveRunning{})) ||
		old != nil && (!d.separateFrom(*old) || previous.Previous() != plan.Previous) {
		return ErrRegistration
	}
	called, done := false, false
	err := native.WithStopped(ctx, d.Approval, func() error {
		if called || ctx.Err() != nil {
			done = false
			return ErrRegistration
		}
		called = true
		file, target, e := d.pinReplica(sys, plan, l)
		if e != nil {
			return ErrRegistration
		}
		lease, e := leaseDisk(ctx, file, int64(plan.Bytes))
		if e != nil {
			file.Close()
			return ErrRegistration
		}
		defer lease.close()
		var retained *diskLease
		var prior migration.VMGuard
		if old != nil {
			var original *os.File
			original, prior, e = old.pinReplica(sys, plan, l)
			if e != nil {
				return ErrRegistration
			}
			retained, e = leaseDisk(ctx, original, int64(plan.Bytes))
			if e != nil {
				original.Close()
				return ErrRegistration
			}
			defer retained.close()
			a, ea := file.Stat()
			b, eb := original.Stat()
			if ea != nil || eb != nil || os.SameFile(a, b) {
				return ErrRegistration
			}
		}
		current := func() bool {
			return lease.current() && (retained == nil || retained.current())
		}
		check := func() error {
			if !current() || !vacantReplica(file) || !d.recheckReplica(sys, file) ||
				old != nil && !old.recheckReplica(sys, retained.file) || !vacantReplica(file) || !current() {
				return ErrRegistration
			}
			return nil
		}
		if check() != nil || step(target, prior, check) != nil || check() != nil {
			return ErrRegistration
		}
		done = true
		return nil
	})
	if err != nil || !done || ctx.Err() != nil {
		return ErrRegistration
	}
	return nil
}
