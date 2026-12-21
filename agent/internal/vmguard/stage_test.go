package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type staging struct {
	pair
	slot  Slot
	offer DiskOffer
	data  []byte
}

func (p pair) vacantSlot(t *testing.T) Slot {
	t.Helper()
	slot, err := p.dst.d.emptySlot(p.dst.a, p.dst.s)
	must(t, err)
	return slot
}

func newStaging(t *testing.T) staging {
	t.Helper()
	p := newPair(t)
	o, b := p.seal(t)
	return staging{p, p.vacantSlot(t), o, b}
}

func (x staging) path() string { return filepath.Join(filepath.Dir(x.dst.d.disk), stageName(x.intent)) }
func (x staging) receive(ctx context.Context, fn DiskFetch) (Staged, error) {
	return x.slot.Receive(ctx, x.receiver.Node, x.owner.Node, x.intent, x.offer, fn)
}
func (x staging) source(t *testing.T, offset, limit int) DiskFetch {
	t.Helper()
	return func(_ context.Context, g migration.Grant, h http.Header) (*http.Response, error) {
		t.Helper()
		tag := strconv.Quote(x.offer.Manifest.SHA256)
		if g != x.offer.Grant || h.Get("If-Match") != tag || h.Get("Accept-Encoding") != "identity" {
			t.Fatal("unexpected source request")
		}
		start := ""
		out := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: int64(len(x.data) - offset)}
		out.Header.Set("ETag", tag)
		if offset != 0 {
			start = fmt.Sprintf("bytes=%d-", offset)
			out.StatusCode = http.StatusPartialContent
			out.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, len(x.data)-1, len(x.data)))
		}
		if h.Get("Range") != start {
			t.Fatalf("wrong range %q for offset %d", h.Get("Range"), offset)
		}
		out.Body = io.NopCloser(bytes.NewReader(x.data[offset:limit]))
		return out, nil
	}
}

func (x staging) inactive(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(x.dst.d.disk); !os.IsNotExist(err) {
		t.Fatal("final disk created during staging")
	}
	b, err := os.ReadFile(x.dst.d.disk + ".retained")
	must(t, err)
	if !bytes.HasPrefix(b, []byte("retained")) {
		t.Fatal("retained disk overwritten")
	}
	if _, err := x.guard.ReserveStart(); err == nil {
		t.Fatal("source started")
	}
	files, err := os.ReadDir(x.receiver.Dir)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("staging created destination authority")
	}
}

func forbiddenFetch(t *testing.T) DiskFetch {
	t.Helper()
	return func(context.Context, migration.Grant, http.Header) (*http.Response, error) {
		t.Fatal("unexpected request to a peer")
		return nil, ErrTransfer
	}
}

func (x staging) partial(t *testing.T) {
	t.Helper()
	r, err := x.receive(t.Context(), x.source(t, 0, 137))
	if err == nil || r != (Staged{}) {
		t.Fatal("partial stage accepted")
	}
	x.inactive(t)
	f, err := os.Stat(x.path())
	must(t, err)
	if f.Mode().Perm() != 0600 || f.Size() != 137 {
		t.Fatal("unprotected or lost partial file")
	}
}

func TestCapacityRejectsUnverifiedAndSparseReservations(t *testing.T) {
	for _, c := range []struct {
		length, sectors, available, size uint64
		ok                               bool
	}{
		{0, 0, 1, 4096, false}, {1, 0, 1, 4096, false}, {512, 0, 1, 0, false},
		{8192, 0, 1, 4096, false}, {8192, 0, 2, 4096, true}, {8192, 7, 1, 4096, false},
		{8192, 8, 1, 4096, true}, {8192, 16, 0, 4096, true}, {8192, 17, 0, 4096, false},
		{1 << 51, 0, ^uint64(0), 4096, true}, {1 << 51, 0, 0, 4096, false},
	} {
		if enoughSpace(c.length, c.sectors, c.available, c.size) != c.ok {
			t.Fatalf("capacity %+v", c)
		}
	}
}

func TestStageResumesAfterRestartAndStaysInert(t *testing.T) {
	x := newStaging(t)
	x.partial(t)
	x.slot = x.vacantSlot(t)
	r, err := x.receive(t.Context(), x.source(t, 137, len(x.data)))
	must(t, err)
	if r == (Staged{}) || r.file.Mode != 0600 {
		t.Fatal("missing private receipt")
	}
	x.inactive(t)
	got, err := os.ReadFile(x.path())
	must(t, err)
	if !bytes.Equal(got, x.data) {
		t.Fatal("wrong disk")
	}
	again, err := x.receive(t.Context(), forbiddenFetch(t))
	must(t, err)
	if again != r {
		t.Fatal("retry discarded verified object")
	}
	for _, value := range []any{x.slot, r} {
		b, err := json.Marshal(value)
		must(t, err)
		if string(b) != "{}" || strings.Contains(fmt.Sprintf("%v %+v %#v", value, value, value), "orbit") {
			t.Fatal("stage leaked")
		}
	}
	// Never replace even a byte-for-byte copy at the approved name.
	rawFile(t, x.dst.d.disk, x.dst.a)
	if _, err = x.receive(t.Context(), forbiddenFetch(t)); err != ErrOccupied {
		t.Fatal("reused occupied slot")
	}
	if _, err = x.dst.d.emptySlot(x.dst.a, x.dst.s); err != ErrOccupied {
		t.Fatal("planned on top of an existing disk")
	}
}

func TestStageRejectsUnauthenticatedOrMismatchedInput(t *testing.T) {
	x := newStaging(t)
	for i, alter := range []func(*staging){
		func(a *staging) { a.receiver.Node = uuid.NewString() },
		func(a *staging) { a.owner.Node = uuid.NewString() },
		func(a *staging) { a.intent.Transaction = uuid.NewString() },
		func(a *staging) { a.intent.Workload = uuid.NewString() },
		func(a *staging) { a.intent.KeepStopped = false },
		func(a *staging) { a.intent.Digest = a.offer.Grant.Digest },
		func(a *staging) { a.offer.Grant.VM = false },
		func(a *staging) { a.offer.Grant.Epoch++ },
		func(a *staging) { a.offer.Grant.Digest = a.offer.Manifest.SHA256 },
		func(a *staging) { a.offer.Manifest.SHA256 = strings.Repeat("a", 64) },
		func(a *staging) { a.offer.Manifest.Length-- },
		func(a *staging) { a.slot.d.portable[0] ^= 1 },
		func(a *staging) { a.slot.d.cpu = "host-passthrough" },
		func(a *staging) { a.slot.parent = Registration{} },
		func(a *staging) { a.slot = Slot{} },
	} {
		other := x
		alter(&other)
		if got, err := other.receive(t.Context(), forbiddenFetch(t)); err == nil || got != (Staged{}) {
			t.Fatalf("case %d bypassed verification", i)
		}
	}
	if _, err := os.Lstat(x.path()); !os.IsNotExist(err) {
		t.Fatal("unauthorized staging mutation")
	}
	x.inactive(t)
}

func TestStageRefusesAliasesAndSubstitution(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "fifo", "missing-marker", "copied-marker", "mode", "extra", "moved-parent", "overlong", "occupied", "lease", "new-transaction-digest"} {
		t.Run(kind, func(t *testing.T) {
			x := newStaging(t)
			x.partial(t)
			path := x.path()
			switch kind {
			case "symlink", "fifo", "copied-marker":
				must(t, os.Rename(path, path+".held"))
				switch kind {
				case "symlink":
					must(t, os.Symlink(path+".held", path))
				case "fifo":
					must(t, unix.Mkfifo(path, 0600))
				case "copied-marker":
					var mark [32]byte
					_, err := unix.Getxattr(path+".held", marker, mark[:])
					must(t, err)
					must(t, os.WriteFile(path, []byte("private"), 0600))
					must(t, unix.Setxattr(path, marker, mark[:], 0))
				}
			case "hardlink":
				must(t, os.Link(path, path+".link"))
			case "missing-marker":
				must(t, unix.Removexattr(path, marker))
			case "mode":
				must(t, os.Chmod(path, 0644))
			case "extra":
				must(t, unix.Setxattr(path, "user.extra", []byte("1"), 0))
			case "moved-parent":
				old := filepath.Dir(path)
				must(t, os.Rename(old, old+".old"))
				must(t, os.Mkdir(old, 0700))
				must(t, unix.Setxattr(old, access, aclBytes(x.dst.a.RuntimeUID, true), 0))
				must(t, os.Rename(old+".old/"+filepath.Base(path), path))
			case "overlong":
				must(t, os.Truncate(path, x.offer.Manifest.Length+1))
			case "occupied":
				must(t, os.Symlink("missing", x.dst.d.disk))
			case "lease":
				file, err := os.Open(path)
				must(t, err)
				defer file.Close()
				must(t, unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB))
			case "new-transaction-digest":
				m := x.offer.Manifest
				m.SHA256 = strings.Repeat("1", 64)
				var err error
				x.offer, err = x.src.d.offer(x.src.a, x.intent, m)
				must(t, err)
			}
			if r, err := x.receive(t.Context(), forbiddenFetch(t)); err == nil || r != (Staged{}) {
				t.Fatal("modified staging file accepted")
			}
		})
	}
}

func TestStagePreservesSafetyOnFailure(t *testing.T) {
	for _, kind := range []string{"cancel", "bad-prefix", "bad-body", "rename", "new-final", "concurrent", "redirect", "source-error", "nil-response"} {
		t.Run(kind, func(t *testing.T) {
			x := newStaging(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			x.partial(t)
			if kind == "bad-prefix" {
				update(t, x.path(), 0, "X")
			}
			fetch := x.source(t, 137, len(x.data))
			r, err := x.receive(ctx, func(ctx context.Context, g migration.Grant, h http.Header) (*http.Response, error) {
				switch kind {
				case "cancel":
					cancel()
				case "rename":
					must(t, os.Rename(x.path(), x.path()+".other"))
				case "new-final":
					must(t, os.WriteFile(x.dst.d.disk, []byte("independent"), 0600))
				case "concurrent":
					if _, e := x.receive(ctx, forbiddenFetch(t)); e != ErrBusy {
						t.Fatal("second transfer entered directory")
					}
					return nil, ErrBusy
				case "bad-body":
					x.data[150] ^= 1
				case "redirect":
					return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody}, nil
				case "source-error":
					return nil, errors.New("private-marker")
				case "nil-response":
					return nil, nil
				}
				return fetch(ctx, g, h)
			})
			if err == nil || r != (Staged{}) || strings.Contains(err.Error(), "private-marker") {
				t.Fatal("unsafe transfer result")
			}
			if kind == "new-final" {
				b, e := os.ReadFile(x.dst.d.disk)
				must(t, e)
				if string(b) != "independent" {
					t.Fatal("overwritten final disk")
				}
			} else {
				x.inactive(t)
			}
			if kind == "bad-body" || kind == "bad-prefix" {
				file, e := os.Stat(x.path())
				must(t, e)
				if file.Size() != 0 {
					t.Fatal("corrupted data retained as a resumable prefix")
				}
			}
			if kind == "cancel" {
				file, e := os.Stat(x.path())
				must(t, e)
				if file.Size() != 137 || !errors.Is(err, context.Canceled) {
					t.Fatal("cancellation must preserve the original partial file")
				}
				_, e = x.receive(t.Context(), x.source(t, 137, len(x.data)))
				must(t, e)
			}
		})
	}
}
