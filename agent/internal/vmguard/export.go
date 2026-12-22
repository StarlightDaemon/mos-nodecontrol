package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

var (
	ErrTransfer = errors.New("could not verify the stopped VM disk transfer")
	ErrBusy     = errors.New("the VM disk or its staging area is in use")
)

// DiskOffer is data for an authenticated transfer. A matching checksum is
// never proof of a peer's identity or an administrator's intent.
type DiskOffer struct {
	Grant    migration.Grant   `json:"grant"`
	Manifest artifact.Manifest `json:"manifest"`
}

// Commit to an exact transaction, portable definition and byte stream.
// Each side supplies its own approved identity and local placements.
func (d Definition) offer(a Approval, intent migration.Grant, m artifact.Manifest) (DiskOffer, error) {
	if len(m.SHA256) != 2*sha256.Size {
		return DiskOffer{}, ErrTransfer
	}
	checksum, err := hex.DecodeString(m.SHA256)
	if !intent.ValidVMIntent() || !d.approved(a) || d.HostCPU() || d.portable == ([32]byte{}) ||
		m.Length != int64(a.Bytes) || err != nil || len(checksum) != sha256.Size || hex.EncodeToString(checksum) != m.SHA256 {
		return DiskOffer{}, ErrTransfer
	}
	raw, err := json.Marshal(struct {
		Protocol string
		Intent   migration.Grant
		Layout   [32]byte
		Disk     artifact.Manifest
	}{"nodecontrol/stopped-vm/1", intent, d.portable, m})
	if err != nil {
		return DiskOffer{}, ErrTransfer
	}
	sum := sha256.Sum256(raw)
	intent.Digest = hex.EncodeToString(sum[:])
	return DiskOffer{intent, m}, nil
}

func diskManifest(ctx context.Context, f *os.File, size uint64) (artifact.Manifest, error) {
	h := sha256.New()
	n, err := io.Copy(h, artifact.Section(ctx, f, int64(size)))
	if err != nil || n != int64(size) || ctx.Err() != nil {
		return artifact.Manifest{}, ErrTransfer
	}
	return artifact.Manifest{Length: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

type stamp struct {
	Object            object
	Modified, Changed unix.Timespec
}

func diskStamp(f *os.File, size uint64) (stamp, error) {
	fd := int(f.Fd())
	obj, err := identify(fd, false, size)
	var st unix.Stat_t
	if err != nil || unix.Fstat(fd, &st) != nil {
		return stamp{}, ErrChanged
	}
	return stamp{obj, st.Mtim, st.Ctim}, nil
}

// Stream is called only inside the fenced observation. It must not retain
// the reader or advance ownership. Only a successful return from Export
// validates the full observation, including the post-transfer checks.
type Stream func(DiskOffer, *io.SectionReader) error

// StoppedSource is local configuration, never input supplied by a peer.
type StoppedSource struct {
	d        Definition
	a        Approval
	approved Registration
	ledger   migration.Ledger
	intent   migration.Grant
	sys      localSystem
}

func (s StoppedSource) String() string   { return "[local stopped VM source]" }
func (s StoppedSource) GoString() string { return s.String() }

func (d Definition) Source(a Approval, approved Registration, l migration.Ledger, intent migration.Grant) (StoppedSource, error) {
	sys, err := trustedSystem(a)
	if err != nil {
		return StoppedSource{}, err
	}
	if d.HostCPU() || !d.approved(a) || approved == (Registration{}) || !intent.ValidVMIntent() || l.Node != intent.Source {
		return StoppedSource{}, ErrTransfer
	}
	return StoppedSource{d, a, approved, l, intent, sys}, nil
}

// Require the independently authenticated destination both at export
// and at handover. Only disclose fixed errors across the caller boundary.
func (s StoppedSource) withStopped(ctx context.Context, peer string, native NativeExclusion, op func(migration.VMGuard) error) error {
	if ctx.Err() != nil || native == nil || s.d.HostCPU() || !s.intent.ValidVMIntent() || s.ledger.Node != s.intent.Source || peer != s.intent.Destination {
		return ErrTransfer
	}
	var called, completed bool
	err := native.WithStopped(ctx, s.a, func() error {
		if called || ctx.Err() != nil {
			return ErrTransfer
		}
		called = true
		now, err := s.d.inspect(s.a, s.sys)
		if err != nil {
			return err
		}
		guard, err := s.approved.Guard(s.ledger, s.intent.Workload, now)
		if err != nil {
			return err
		}
		err = op(guard)
		completed = err == nil
		return err
	})
	if err != nil {
		switch err {
		case ErrBusy, ErrChanged, ErrTransfer, ErrRegistration, ErrParent, ErrPoolAccess, migration.ErrAuthority:
			return err
		default:
			return ErrTransfer
		}
	}
	if !completed || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

// Export holds native writer exclusion and the ledger throughout the read.
// The advisory lock is only for other cooperating file users.
func (s StoppedSource) Export(ctx context.Context, peer string, native NativeExclusion, send Stream) (DiskOffer, error) {
	if send == nil {
		return DiskOffer{}, ErrTransfer
	}
	var offer DiskOffer
	err := s.withStopped(ctx, peer, native, func(guard migration.VMGuard) error {
		return guard.WithFenced(s.intent, func() error {
			var err error
			offer, err = s.readFenced(ctx, send)
			return err
		})
	})
	if err != nil {
		return DiskOffer{}, err
	}
	return offer, nil
}

// Handover must follow authenticated preparation of this exact offer.
// Recompute the hash under exclusion inside the ledger transition. No
// uncommitted grant can escape, even if verification or persistence fails.
func (s StoppedSource) Handover(ctx context.Context, preparedBy string, native NativeExclusion, offer DiskOffer) (migration.Grant, error) {
	return s.handover(ctx, preparedBy, native, offer, nil)
}

func (s StoppedSource) handover(ctx context.Context, preparedBy string, native NativeExclusion, offer DiskOffer, check func() error) (migration.Grant, error) {
	expected, err := s.d.offer(s.a, s.intent, offer.Manifest)
	if err != nil || expected != offer {
		return migration.Grant{}, ErrTransfer
	}
	var grant migration.Grant
	err = s.withStopped(ctx, preparedBy, native, func(guard migration.VMGuard) error {
		var e error
		grant, e = guard.Relinquish(preparedBy, offer.Grant, func() error {
			current, err := s.readFenced(ctx, nil)
			if err != nil {
				return err
			}
			if current != offer {
				return ErrChanged
			}
			if check != nil {
				return check()
			}
			return nil
		})
		return e
	})
	if err != nil {
		return migration.Grant{}, err
	}
	return grant, nil
}

// Call only inside both locks. A nil stream is a local verification.
func (s StoppedSource) readFenced(ctx context.Context, send Stream) (DiskOffer, error) {
	var f *os.File
	current, err := s.sys.observe(s.d, s.a, false, &f)
	if err != nil {
		return DiskOffer{}, err
	}
	defer f.Close()
	if s.approved.Check(current) != nil {
		return DiskOffer{}, ErrChanged
	}
	if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return DiskOffer{}, ErrBusy
	}
	before, err := diskStamp(f, s.a.Bytes)
	if err != nil {
		return DiskOffer{}, err
	}
	manifest, err := diskManifest(ctx, f, s.a.Bytes)
	if err != nil {
		return DiskOffer{}, err
	}
	if now, e := diskStamp(f, s.a.Bytes); e != nil || now != before {
		return DiskOffer{}, ErrChanged
	}
	offer, err := s.d.offer(s.a, s.intent, manifest)
	if err != nil {
		return DiskOffer{}, err
	}
	if send != nil && send(offer, artifact.Section(ctx, f, int64(s.a.Bytes))) != nil {
		return DiskOffer{}, ErrTransfer
	}
	again, err := s.d.inspect(s.a, s.sys)
	if err != nil || s.approved.Check(again) != nil {
		return DiskOffer{}, ErrChanged
	}
	if now, e := diskStamp(f, s.a.Bytes); e != nil || now != before || ctx.Err() != nil {
		return DiskOffer{}, ErrChanged
	}
	return offer, nil
}
