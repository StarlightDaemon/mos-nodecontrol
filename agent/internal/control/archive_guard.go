package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
)

var errArchiveFile = errors.New("the private transfer file or its storage could not be verified. Check the move on both servers before resuming")

// Keep the transfer directory, the data descriptor and the original file
// identity together. An incoming prefix is mutable only by this receiver.
type archiveFile struct {
	dir, data *os.File
	name      string
	initial   os.FileInfo
}

func (f *archiveFile) close() {
	f.data.Close()
	f.dir.Close()
}

func (a runtimeAdapter) archive(g migration.Grant, incoming bool) (*archiveFile, error) {
	if a.dir == nil || !a.dir.Mounted() || a.p.ID != g.Workload || vmGrant(g) {
		return nil, errArchiveFile
	}
	if err := a.checkProtection(g); err != nil {
		return nil, err
	}
	name := stageKey(g) + ".archive"
	if incoming {
		name = stageKey(g) + ".incoming"
	}
	dir, err := privatefile.Pin(a.dir.Path(), true)
	if err != nil {
		return nil, errArchiveFile
	}
	data, err := privatefile.OpenTransfer(dir, name, incoming)
	if err != nil {
		dir.Close()
		return nil, errArchiveFile
	}
	st, err := data.Stat()
	if err != nil || st.Size() < 0 || uint64(st.Size()) > a.p.Guest.Archive || (!incoming && st.Size() == 0) {
		data.Close()
		dir.Close()
		return nil, errArchiveFile
	}
	return &archiveFile{dir, data, name, st}, nil
}

// Check the same private file and exact length after receiving. For a
// source archive also reject an in-place rewrite, even at the same size.
func (f *archiveFile) check(size int64, source bool) error {
	now, err := privatefile.CheckTransfer(f.dir, f.name, f.data)
	if err != nil || now.Size() != size || !os.SameFile(now, f.initial) {
		return errArchiveFile
	}
	if source {
		first, last := f.initial.Sys().(*syscall.Stat_t), now.Sys().(*syscall.Stat_t)
		if first.Ctim != last.Ctim || first.Mtim != last.Mtim {
			return errArchiveFile
		}
	}
	return nil
}

func (f *archiveFile) manifest(ctx context.Context) (artifact.Manifest, error) {
	h := sha256.New()
	size := f.initial.Size()
	n, err := io.Copy(h, artifact.Section(ctx, f.data, size))
	if err != nil || n != size || ctx.Err() != nil || f.check(size, true) != nil {
		return artifact.Manifest{}, errArchiveFile
	}
	return artifact.Manifest{Length: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// Bound the interval between storage, ownership and permission checks on
// both fast and slow links. The local lock is checked on every read.
const (
	archiveWindow          = 4 << 20
	archiveSessionInterval = 15 * time.Second
)

type archiveReader struct {
	reader       io.Reader
	adapter      runtimeAdapter
	file         *archiveFile
	grant        migration.Grant
	incoming     bool
	remaining    int
	next, verify time.Time
}

func (a runtimeAdapter) checkedArchive(data io.Reader, f *archiveFile, g migration.Grant, incoming bool) *archiveReader {
	return &archiveReader{reader: data, adapter: a, file: f, grant: g, incoming: incoming, verify: time.Now().Add(archiveSessionInterval)}
}

func (r *archiveReader) current() bool {
	a, g := r.adapter, r.grant
	if a.ctx.Err() != nil || !a.s.currentWrite(a.ctx) {
		return false
	}
	if !time.Now().Before(r.verify) {
		if !a.s.Write.Authorized(a.ctx) || !a.s.currentWrite(a.ctx) {
			return false
		}
		r.verify = time.Now().Add(archiveSessionInterval)
	}
	if r.remaining != 0 && time.Now().Before(r.next) {
		return true
	}
	if !a.dir.Mounted() {
		return false
	}
	if r.incoming {
		// Destination preparation already holds the ledger. Never reenter it.
		st, err := privatefile.CheckTransfer(r.file.dir, r.file.name, r.file.data)
		if err != nil || st.Size() > a.offer.Manifest.Length || a.s.checkAccess(a.ctx, g.Source, "workload") != nil {
			return false
		}
	} else {
		phase, _, current, err := a.s.ledger().Inspect(g.Workload)
		if err != nil || (phase != "fenced" && phase != "relinquished") || current != g ||
			r.file.check(r.file.initial.Size(), true) != nil || a.s.checkAccess(a.ctx, g.Destination, "workload") != nil {
			return false
		}
	}
	r.remaining = archiveWindow
	r.next = time.Now().Add(time.Second)
	return a.s.currentWrite(a.ctx) && a.ctx.Err() == nil
}

func (r *archiveReader) Read(p []byte) (int, error) {
	if !r.current() {
		return 0, errArchiveFile
	}
	n, err := r.reader.Read(p[:min(len(p), r.remaining)])
	// An incoming read can block across a lock, revocation or pool change.
	// Discard those bytes before the receiver can append them.
	if n > 0 && !r.current() {
		return 0, errArchiveFile
	}
	r.remaining -= n
	return n, err
}
