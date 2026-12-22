package vmguard

import (
	"context"
	"encoding/binary"
	"io"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// On the authenticated, single-use connection each side already knows
// the exact reviewed manifest. The only variable input to a disk read is
// an offset within that file. No names, addresses or paths cross the wire.
const (
	copyDisk       byte = 1
	replayGrant    byte = 2
	exportVerified byte = 3
	diskPrepared   byte = 4
	ownerReleased  byte = 5
	ownerAccepted  byte = 6
	moveConfirmed  byte = 7
)

type stoppedStream struct {
	ctx    context.Context
	wire   io.ReadWriter
	review stoppedChannel
	peer   string
}

func (s stoppedStream) check() error { return s.review.check(s.ctx, s.peer) }

func (s stoppedStream) write(p []byte) error {
	if s.check() != nil {
		return ErrTransfer
	}
	if n, err := s.wire.Write(p); err != nil || n != len(p) {
		return ErrTransfer
	}
	return nil
}

func (s stoppedStream) send(code byte) error { return s.write([]byte{code}) }

func (s stoppedStream) next() (byte, error) {
	var b [1]byte
	if _, err := io.ReadFull(s.wire, b[:]); err != nil || s.check() != nil {
		return 0, ErrTransfer
	}
	return b[0], nil
}

func (s stoppedStream) expect(want byte) error {
	if got, err := s.next(); err != nil || got != want {
		return ErrTransfer
	}
	return nil
}

// Bound the amount sent or staged before another local authority check.
// Neither a partial file nor a successful transfer grants start permission.
const reviewIntervalBytes = 4 << 20

type reviewedReader struct {
	stream    stoppedStream
	src       io.Reader
	remaining int
}

func (r *reviewedReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		if r.stream.check() != nil {
			return 0, ErrTransfer
		}
		r.remaining = reviewIntervalBytes
	}
	n, err := r.src.Read(p[:min(len(p), r.remaining)])
	r.remaining -= n
	return n, err
}

func (s stoppedStream) export(offer DiskOffer, f *io.SectionReader) error {
	if offer != s.review.Offer || s.send(copyDisk) != nil {
		return ErrTransfer
	}
	var b [8]byte
	if _, err := io.ReadFull(s.wire, b[:]); err != nil {
		return ErrTransfer
	}
	offset := binary.BigEndian.Uint64(b[:])
	if offset > uint64(offer.Manifest.Length) || s.check() != nil {
		return ErrTransfer
	}
	remaining := offer.Manifest.Length - int64(offset)
	if _, err := f.Seek(int64(offset), io.SeekStart); err != nil {
		return ErrTransfer
	}
	if _, err := io.CopyN(s.wire, &reviewedReader{stream: s, src: f}, remaining); err != nil {
		return ErrTransfer
	}
	return nil
}

func (s stoppedStream) offset(start int64) error {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(start))
	return s.write(b[:])
}

// Adapt the exact-length stream to the same resume and verification code
// as the archive path. Only the local staging file determines the offset.
func (s stoppedStream) receive(slot Slot, local string, intent migration.Grant) (Staged, error) {
	offer := s.review.Offer
	m := offer.Manifest
	// A previous attempt may already have installed the verified object.
	// An occupied name requires its independent receipt, never a new copy.
	dir, err := slot.holdDirectory()
	if err != nil {
		return Staged{}, ErrTransfer
	}
	vacant := slot.vacant(dir)
	dir.Close()
	var staged Staged
	requested := false
	if vacant {
		staged, err = slot.stageDisk(s.ctx, local, s.peer, intent, offer, func(f *os.File) error {
			return artifact.ReceiveStream(s.ctx, f, m, func(start int64) (io.Reader, error) {
				if requested || s.offset(start) != nil {
					return nil, ErrTransfer
				}
				requested = true
				return &reviewedReader{stream: s, src: io.LimitReader(s.wire, m.Length-start)}, nil
			})
		})
	} else {
		_, staged, err = slot.d.recoverInstalled(s.ctx, slot.a, local, s.peer, intent, offer, slot.sys)
	}
	if err != nil || slot.parent.Check(staged.parent) != nil || !requested && s.offset(m.Length) != nil {
		return Staged{}, ErrTransfer
	}
	return staged, nil
}
