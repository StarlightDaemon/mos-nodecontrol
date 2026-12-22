package vmguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

type routeCase struct {
	staging
	send, receiveReview stoppedChannel
	target              StoppedTarget
	sending, receiving  NativeExclusion
}

func testMember(t *testing.T) (migration.Ledger, string, *identity.Identity) {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "state")
	id, _, err := identity.LoadOrCreate(dir)
	must(t, err)
	l := ledger(t)
	l.Node = id.NodeID
	return l, dir, id
}

func pairMember(t *testing.T, dir string, other *identity.Identity, host int) federation.LinkAccess {
	t.Helper()
	must(t, federation.SetPairingLock(dir, false))
	peer := federation.Peer{NodeID: other.NodeID, Fingerprint: other.Fingerprint, Endpoint: fmt.Sprintf("[fd00::%d]:4444", host), Added: time.Now().Unix()}
	must(t, (federation.FileRegistry{Dir: dir}).Add(peer, federation.PairingWindowID(dir)))
	must(t, federation.SetPairingLock(dir, true))
	return allowMove(t, dir, peer.NodeID)
}

func allowMove(t *testing.T, dir, node string) federation.LinkAccess {
	t.Helper()
	row, err := federation.AccessFor(dir, node)
	must(t, err)
	row.Allow = federation.Permissions{Inventory: true, Workloads: true}
	must(t, federation.SetAccess(dir, row))
	row, err = federation.AccessFor(dir, node)
	must(t, err)
	return row
}

func approvedOffer(o DiskOffer) func(context.Context, DiskOffer) error {
	return func(ctx context.Context, actual DiskOffer) error {
		if actual != o {
			return ErrTransfer
		}
		return ctx.Err()
	}
}

func newRoute(t *testing.T) routeCase {
	t.Helper()
	return routeFixture(t, true)
}

func routeFixture(t *testing.T, fenced bool) routeCase {
	t.Helper()
	return storageRoute(t, fenced, false, false)
}

func storageRoute(t *testing.T, fenced, fromEncrypted, toEncrypted bool) routeCase {
	t.Helper()
	a, first, aid := testMember(t)
	b, second, bid := testMember(t)
	left := pairMember(t, first, bid, 2)
	right := pairMember(t, second, aid, 1)
	src, dst := newFixture(t), newFixture(t)
	if fromEncrypted {
		src.encrypted()
	}
	if toEncrypted {
		dst.encrypted()
	}
	a.Dir = filepath.Join(src.a.Pool, "data", "authority")
	b.Dir = filepath.Join(dst.a.Pool, "data", "authority")
	must(t, os.Mkdir(a.Dir, 0700))
	must(t, os.Mkdir(b.Dir, 0700))
	p := pairWithLedgers(t, src, dst, a, b)
	var offer DiskOffer
	var data []byte
	if fenced {
		offer, data = p.seal(t)
	} else {
		// Expected bytes for assertions only. Neither participant receives
		// a measurement before the source actually fences and exports.
		var err error
		data, err = os.ReadFile(src.d.disk)
		must(t, err)
		offer, err = src.d.offer(src.a, p.intent, artifact.Manifest{Length: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
		must(t, err)
	}
	x := staging{p, p.vacantSlot(t), offer, data}
	return routeCase{x, stoppedChannel{first, left, offer, approvedOffer(offer), [32]byte{1}}, stoppedChannel{second, right, offer, approvedOffer(offer), [32]byte{1}},
		StoppedTarget{x.slot, b, x.intent, nil}, exclusive{a: p.src.a}, exclusive{a: p.dst.a}}
}

// Captures only synthetic, encrypted test frames. No network listener.
type captureConn struct {
	net.Conn
	bytes.Buffer
	cut int
}

func (c *captureConn) Write(b []byte) (int, error) {
	if c.cut != 0 && c.Len()+len(b) > c.cut {
		_ = c.Conn.Close()
		return 0, net.ErrClosed
	}
	c.Buffer.Write(b)
	return c.Conn.Write(b)
}
func (c *captureConn) Read(b []byte) (int, error) { return c.Conn.Read(b) }

func (x routeCase) run(t *testing.T, success bool) int {
	t.Helper()
	return x.interrupt(t, success, 0)
}

func (x routeCase) interrupt(t *testing.T, success bool, cut int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	a, b := net.Pipe()
	left, right := &captureConn{Conn: a, cut: cut}, &captureConn{Conn: b}
	received := make(chan error, 1)
	go func() { received <- x.target.receiveStopped(ctx, right, x.receiveReview, x.receiving) }()
	sent := x.stopped().sendStopped(ctx, left, x.send, x.sending)
	result := <-received
	if (sent == nil) != success || (result == nil) != success || ctx.Err() != nil {
		t.Fatalf("send %v receive %v timeout %v", sent, result, ctx.Err())
	}
	if !success && (sent != ErrTransfer || result != ErrTransfer) {
		t.Fatal("private error escaped")
	}
	for _, wire := range [][]byte{left.Bytes(), right.Bytes()} {
		for _, item := range []string{"private-disk-marker", "end of disk", x.src.d.disk, x.dst.d.disk, x.offer.Manifest.SHA256, x.intent.Transaction, x.send.Access.Review} {
			if bytes.Contains(wire, []byte(item)) {
				t.Fatal("clear data on relay")
			}
		}
	}
	return left.Len()
}

func (x routeCase) positions(t *testing.T, source, dest string) {
	t.Helper()
	for _, v := range []struct {
		l    migration.Ledger
		want string
	}{{x.owner, source}, {x.receiver, dest}} {
		phase, _, g, err := v.l.Inspect(x.intent.Workload)
		must(t, err)
		if phase != v.want {
			t.Fatalf("expected %q got %q", v.want, phase)
		}
		if phase != "" && phase != "fenced" && g != x.offer.Grant {
			t.Fatal("different transaction")
		}
	}
	if _, err := x.guard.ReserveStart(); err == nil {
		t.Fatal("source start after fence")
	}
}

func TestStoppedRouteMovesAndReturnsOnAuthenticatedStream(t *testing.T) {
	checkStoppedRoundTrip(t, newRoute(t))
}

func checkStoppedRoundTrip(t *testing.T, x routeCase) {
	t.Helper()
	if size := x.run(t, true); size <= len(x.data) {
		t.Fatal("disk transfer missing")
	}
	x.positions(t, "transferred", "owner")
	if size := x.run(t, true); size >= len(x.data)/2 {
		t.Fatal("a committed grant triggered a new export")
	}
	fresh := x.dst.read(t)
	dst := x.inspectFinal(t, fresh)
	run, err := dst.ReserveStart()
	must(t, err)
	must(t, dst.Recheck(run))
	update(t, x.dst.d.disk, 327, "write after the first move")
	must(t, dst.FinishRun(run, func(migration.VMRun) error { return nil }))

	p := pair{src: x.dst, dst: x.src, owner: x.receiver, receiver: x.owner, approved: fresh, guard: dst,
		intent: migration.Grant{VM: true, KeepStopped: true, ProtectedVM: x.dst.a.Encrypted, Epoch: 3, Workload: x.intent.Workload, Source: x.receiver.Node, Destination: x.owner.Node, Transaction: uuid.NewString()}}
	p.dst.a.RelativeDisk = filepath.Join(filepath.Dir(x.src.a.RelativeDisk), "return.raw")
	p.dst.d = parsed(t, strings.Replace(layout, "root.raw", "return.raw", 1))
	p.dst.d.disk = filepath.Join(p.dst.a.Pool, p.dst.a.RelativeDisk)
	offer, data := p.seal(t)
	y := staging{p, p.vacantSlot(t), offer, data}
	prior := Retained{x.src.d, x.src.a, x.approved, x.offer.Grant}
	left, right := x.receiveReview, x.send
	for _, r := range []*stoppedChannel{&left, &right} {
		r.Offer = offer
		r.Current = approvedOffer(offer)
	}
	back := routeCase{y, left, right, StoppedTarget{y.slot, y.receiver, y.intent, &prior}, exclusive{a: y.src.a}, exclusive{a: y.dst.a}}
	reviewed := back.orderFor(t, back.receiver.Node)
	sendBook, receiveBook := reviewed.localBooks(t)
	got := reviewed.agreeOrder(t, sendBook, receiveBook, back.receiver.Node)
	reviewed.source.Order, reviewed.targetRequest.Order = got, got
	reviewed.source.Authorize, reviewed.targetRequest.Authorize = taskCheck(got), taskCheck(got)
	book := receiveBook.open(t)
	must(t, book.Current(t.Context(), reviewed.source.Order))
	// Altering either an input or a returned prior must not retarget a
	// reviewed destination.
	originalPrior := prior
	prior.Grant.Transaction = uuid.NewString()
	resolved, err := book.Target(t.Context(), reviewed.source.Order)
	must(t, err)
	if resolved.Prior == nil || *resolved.Prior != originalPrior {
		t.Fatal("followed caller mutation")
	}
	resolved.Prior.Grant.Transaction = uuid.NewString()
	prior = originalPrior
	must(t, book.Current(t.Context(), reviewed.source.Order))
	reviewed.target, err = receiveBook.open(t).Target(t.Context(), reviewed.source.Order)
	must(t, err)
	reviewed.confirm(t)
	changed := reviewed
	changed.target.Prior = nil
	changed.transfer(t, false, 0)
	bad := prior
	bad.Grant.Transaction = uuid.NewString()
	changed.target.Prior = &bad
	changed.transfer(t, false, 0)
	must(t, os.Rename(x.src.d.disk, x.src.d.disk+".saved"))
	rawFile(t, x.src.d.disk, x.src.a)
	if book.Current(t.Context(), reviewed.source.Order) == nil {
		t.Fatal("retained substitution")
	}
	reviewed.transfer(t, false, 0)
	must(t, os.Rename(x.src.d.disk, x.src.d.disk+".replacement"))
	must(t, os.Rename(x.src.d.disk+".saved", x.src.d.disk))
	reviewed.transfer(t, true, 0)
	must(t, receiveBook.open(t).Current(t.Context(), reviewed.source.Order))
	back.positions(t, "transferred", "owner")
	original, err := os.ReadFile(x.src.d.disk)
	must(t, err)
	returned, err := os.ReadFile(y.dst.d.disk)
	must(t, err)
	if !bytes.Equal(x.data, original) || !bytes.Equal(returned, data) || !bytes.Contains(returned, []byte("write after the first move")) {
		t.Fatal("return changed retained data or lost writes")
	}
	current := y.dst.read(t)
	guard, err := current.Guard(y.receiver, y.intent.Workload, current)
	must(t, err)
	_, err = guard.ReserveStart()
	must(t, err)
	for _, v := range []any{x.send, x.target} {
		raw, err := json.Marshal(v)
		must(t, err)
		if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %+v %#v", v, v, v), x.intent.Workload) {
			t.Fatal("private approval escaped")
		}
	}
}
