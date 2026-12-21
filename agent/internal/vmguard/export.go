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

// Export requires separate native writer exclusion for the full operation.
// The advisory lock here only guards other cooperating file users. No
// endpoint, launch hook or native migration is enabled by this API.
func (d Definition) Export(ctx context.Context, a Approval, approved Registration, l migration.Ledger, intent migration.Grant, send Stream) (DiskOffer, error) {
	sys, err := trustedSystem(a)
	if err != nil {
		return DiskOffer{}, err
	}
	return d.export(ctx, a, approved, l, intent, send, sys)
}

func (d Definition) export(ctx context.Context, a Approval, approved Registration, l migration.Ledger, intent migration.Grant, send Stream, sys localSystem) (DiskOffer, error) {
	if ctx.Err() != nil || send == nil || d.HostCPU() || !intent.ValidVMIntent() || l.Node != intent.Source {
		return DiskOffer{}, ErrTransfer
	}
	first, err := d.inspect(a, sys)
	if err != nil {
		return DiskOffer{}, err
	}
	guard, err := approved.Guard(l, intent.Workload, first)
	if err != nil {
		return DiskOffer{}, err
	}
	var offer DiskOffer
	err = guard.WithFenced(intent, func() error {
		var f *os.File
		current, err := sys.observe(d, a, false, &f)
		if err != nil {
			return err
		}
		defer f.Close()
		if approved.Check(current) != nil {
			return ErrChanged
		}
		if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
			return ErrBusy
		}
		before, err := diskStamp(f, a.Bytes)
		if err != nil {
			return err
		}
		manifest, err := diskManifest(ctx, f, a.Bytes)
		if err != nil {
			return err
		}
		if now, e := diskStamp(f, a.Bytes); e != nil || now != before {
			return ErrChanged
		}
		offer, err = d.offer(a, intent, manifest)
		if err != nil {
			return err
		}
		if send(offer, artifact.Section(ctx, f, int64(a.Bytes))) != nil || ctx.Err() != nil {
			return ErrTransfer
		}
		again, err := d.inspect(a, sys)
		if err != nil || approved.Check(again) != nil {
			return ErrChanged
		}
		if now, e := diskStamp(f, a.Bytes); e != nil || now != before {
			return ErrChanged
		}
		return nil
	})
	if err != nil {
		// An authority I/O error can include local paths. Keep native
		// diagnostics inside the source process.
		switch err {
		case ErrBusy, ErrChanged, ErrTransfer, ErrRegistration, ErrParent, ErrPoolAccess, migration.ErrAuthority:
			return DiskOffer{}, err
		default:
			return DiskOffer{}, ErrTransfer
		}
	}
	return offer, nil
}
