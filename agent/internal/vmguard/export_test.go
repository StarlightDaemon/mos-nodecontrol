package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type inert struct{ failure error }

func (i inert) Quarantine(migration.Grant) error { return i.failure }
func (i inert) Prepare(migration.Grant) error    { return i.failure }

type pair struct {
	src, dst        fixture
	owner, receiver migration.Ledger
	intent          migration.Grant
	approved        Registration
	guard           migration.VMGuard
}

func ledger(t *testing.T) migration.Ledger {
	t.Helper()
	l := migration.Ledger{Dir: filepath.Join(testutil.TempDir(t), "authority"), Node: uuid.NewString()}
	must(t, os.Mkdir(l.Dir, 0700))
	return l
}

func update(t *testing.T, path string, at int64, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteAt([]byte(s), at)
	must(t, err)
	must(t, f.Sync())
	must(t, f.Close())
}

func newPair(t *testing.T) pair {
	t.Helper()
	return pairOn(t, newFixture(t), newFixture(t))
}

func pairOn(t *testing.T, src, dst fixture) pair {
	t.Helper()
	return pairWithLedgers(t, src, dst, ledger(t), ledger(t))
}

func pairWithLedgers(t *testing.T, src, dst fixture, owner, receiver migration.Ledger) pair {
	t.Helper()
	p := pair{src: src, dst: dst, owner: owner, receiver: receiver}
	p.intent = migration.Grant{Workload: uuid.NewString(), Transaction: uuid.NewString(), Source: p.owner.Node, Destination: p.receiver.Node, Epoch: 2, KeepStopped: true, VM: true}
	p.intent.ProtectedVM = src.a.Encrypted
	update(t, p.src.d.disk, 0, "private-disk-marker")
	update(t, p.src.d.disk, int64(p.src.a.Bytes)-16, "end of disk")
	update(t, p.dst.d.disk, 0, "retained")
	must(t, os.Rename(p.dst.d.disk, p.dst.d.disk+".retained"))
	p.approved = p.src.read(t)
	var err error
	p.guard, err = p.approved.Guard(p.owner, p.intent.Workload, p.approved)
	must(t, err)
	must(t, p.guard.Adopt())
	return p
}

func (p pair) stream(ctx context.Context, send Stream) (DiskOffer, error) {
	return p.stopped().Export(ctx, p.receiver.Node, exclusive{a: p.src.a}, send)
}

func (p pair) stopped() StoppedSource {
	return StoppedSource{p.src.d, p.src.a, p.approved, p.owner, p.intent, p.src.s}
}

func (p pair) handover(ctx context.Context, o DiskOffer) (migration.Grant, error) {
	return p.stopped().Handover(ctx, p.receiver.Node, exclusive{a: p.src.a}, o)
}

func (p pair) seal(t *testing.T) (DiskOffer, []byte) {
	t.Helper()
	must(t, p.guard.Fence(p.intent, inert{}))
	var b []byte
	offer, err := p.stream(t.Context(), func(o DiskOffer, r *io.SectionReader) error {
		if r.Size() != int64(p.src.a.Bytes) || !o.Grant.VM || o.Grant.Digest == "" || o.Grant.Digest == o.Manifest.SHA256 {
			t.Fatal("unbound offer")
		}
		var e error
		b, e = io.ReadAll(r)
		return e
	})
	must(t, err)
	return offer, b
}

func TestExportRequiresExactDurableFence(t *testing.T) {
	p := newPair(t)
	reject := func(f pair) {
		t.Helper()
		offer, err := f.stream(t.Context(), func(DiskOffer, *io.SectionReader) error { t.Fatal("unexpected disk access"); return nil })
		if err == nil || offer != (DiskOffer{}) {
			t.Fatal("invalid export")
		}
	}
	reject(p)
	run, err := p.guard.ReserveStart()
	must(t, err)
	reject(p)
	must(t, p.guard.FinishRun(run, func(migration.VMRun) error { return nil }))
	if p.guard.Fence(p.intent, inert{errors.New("not stopped")}) == nil {
		t.Fatal("failed quarantine")
	}
	reject(p)
	must(t, p.guard.Fence(p.intent, inert{}))
	for _, alter := range []func(*pair){
		func(q *pair) { q.intent.KeepStopped = false },
		func(q *pair) { q.intent.VM = false },
		func(q *pair) { q.intent.Workload = uuid.NewString() },
		func(q *pair) { q.intent.Source = uuid.NewString() },
		func(q *pair) { q.intent.Destination = uuid.NewString() },
		func(q *pair) { q.intent.Transaction = uuid.NewString() },
		func(q *pair) { q.intent.Epoch++ },
		func(q *pair) { q.intent.Digest = strings.Repeat("1", 64) },
		func(q *pair) { q.approved = Registration{} },
		func(q *pair) { q.src.d.cpu = "host-passthrough" },
		func(q *pair) { q.src.a.RuntimeUID++ },
	} {
		q := p
		alter(&q)
		reject(q)
	}
	busy, err := os.Open(p.src.d.disk)
	must(t, err)
	must(t, unix.Flock(int(busy.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	reject(p)
	must(t, busy.Close())
	offer, b := p.seal(t)
	if !bytes.HasPrefix(b, []byte("private-disk-marker")) || !bytes.Contains(b[len(b)-20:], []byte("end of disk")) {
		t.Fatal("wrong disk")
	}
	raw, err := json.Marshal(offer)
	must(t, err)
	for _, private := range []string{"orbit", sampleID, "private-disk-marker", "/mnt", "Sample-v1", "root.raw", "RuntimeUID", "tank"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("local metadata in manifest")
		}
	}
	_, err = p.handover(t.Context(), offer)
	must(t, err)
	reject(p)
}

func TestExportDetectsChangesDuringRead(t *testing.T) {
	for _, op := range []string{"write", "rename", "permission", "cancel", "transport", "retry"} {
		t.Run(op, func(t *testing.T) {
			p := newPair(t)
			must(t, p.guard.Fence(p.intent, inert{}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var held *io.SectionReader
			offer, err := p.stream(ctx, func(o DiskOffer, r *io.SectionReader) error {
				held = r
				switch op {
				case "write":
					update(t, p.src.d.disk, 51, "changed")
				case "rename":
					must(t, os.Rename(p.src.d.disk, p.src.d.disk+".old"))
					rawFile(t, p.src.d.disk, p.src.a)
				case "permission":
					must(t, os.Chmod(p.src.d.disk, 0664))
				case "cancel":
					cancel()
				case "transport":
					return errors.New("private-marker")
				case "retry":
					if _, e := p.guard.ReserveStart(); e == nil {
						t.Fatal("start during transfer")
					}
					if e := p.guard.WithFenced(p.intent, func() error { return nil }); e == nil {
						t.Fatal("second export while busy")
					}
					return errors.New("retry")
				}
				return nil
			})
			if err == nil || offer != (DiskOffer{}) || held == nil || strings.Contains(fmt.Sprint(err), "private-marker") {
				t.Fatal("unsafe export")
			}
			if _, err := held.ReadAt(make([]byte, 1), 0); err == nil {
				t.Fatal("retained descriptor after export")
			}
			if _, err := p.guard.ReserveStart(); err == nil {
				t.Fatal("released on interruption")
			}
		})
	}
}

func TestOnlyApprovedPlacementCanDiffer(t *testing.T) {
	p := newPair(t)
	o, _ := p.seal(t)
	withNIC := strings.Replace(layout, "</devices>", nic+"</devices>", 1)
	nicA := parsed(t, withNIC)
	nicB := parsed(t, strings.NewReplacer("br0", "br1", "/tank/", "/data/").Replace(withNIC))
	if nicA.portable != nicB.portable || nicA.digest == nicB.digest {
		t.Fatal("mapped local placements")
	}
	for _, change := range [][2]string{{"02:00:00:00:00:01", "02:00:00:00:00:02"}, {"Sample-v1", "Sample-v2"}, {"pc-i440fx-9.0", "pc-i440fx-9.1"}, {"orbit", "guest"}, {"131072", "262144"}, {"0x04", "0x0a"}, {sampleID, uuid.NewString()}} {
		if parsed(t, strings.ReplaceAll(withNIC, change[0], change[1])).portable == nicA.portable {
			t.Fatalf("ignored %q", change[0])
		}
	}
	a := approved()
	a.Bridge = "br0"
	expected, err := nicA.offer(a, p.intent, o.Manifest)
	must(t, err)
	a.Bridge = "br1"
	a.Pool = "/mnt/data"
	actual, err := nicB.offer(a, p.intent, o.Manifest)
	must(t, err)
	if actual != expected || actual == o {
		t.Fatal("did not bind network and disk mapping")
	}
}
