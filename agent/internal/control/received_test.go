package control

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// A destination deletes each received archive (<key>.incoming) once its
// preparation receipt (<key>.prepared) is written (OL-073, D-085).

type receivedBox struct {
	a, b         testPeer
	workload     string
	failActivate int // activations to fail before one succeeds
}

// newReceivedBox gives two linked servers a workload owned by a. The
// destination's prepare writes the receipt as runtime.py does.
func newReceivedBox(t *testing.T) *receivedBox {
	t.Helper()
	x := &receivedBox{a: newPeer(t, 1), b: newPeer(t, 2), workload: uuid.NewString()}
	a, b := x.a, x.b
	pair(t, a, b)
	pair(t, b, a)
	fixture(t, a, b, x.workload)
	fixture(t, b, a, x.workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.MkdirAll(n.s.ledger().Dir, 0o700))
	}
	must(t, a.s.ledger().Adopt(x.workload))
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "source-check", "quarantine":
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0o600)
		default:
			return errors.New("unexpected source operation " + op)
		}
		return nil
	}
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		case "prepare":
			if data, e := os.ReadFile(filepath.Join(r.dir.Path(), stageKey(g)+".incoming")); e != nil || string(data) != "offline fixture" {
				return errors.New("archive not received")
			}
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".prepared"), []byte(g.Digest), 0o600)
		case "activate":
			if x.failActivate > 0 {
				x.failActivate--
				return errors.New("injected lost activation")
			}
		default:
			return errors.New("unexpected destination operation " + op)
		}
		return nil
	}
	return x
}

func (x *receivedBox) move() error {
	return x.a.s.move(context.Background(), x.workload, x.b.id.NodeID, uuid.NewString(), func(int, string) error { return nil })
}

func (x *receivedBox) stage() string {
	return filepath.Join(x.b.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
}

func (x *receivedBox) key(t *testing.T) string {
	t.Helper()
	_, _, g, err := x.b.s.ledger().Status(x.workload)
	must(t, err)
	return stageKey(g)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestReceivedArchiveDeletedAfterReceipt(t *testing.T) {
	x := newReceivedBox(t)
	stage := x.stage()
	must(t, os.MkdirAll(stage, 0o700))
	k := func(c byte) string { return strings.Repeat(string(c), 64) }
	// Planted before the move: an older leftover with its receipt (deleted),
	// one without a receipt (kept), a link named like an archive with a
	// receipt (kept, its target untouched), an archive whose receipt is a
	// link (kept), and a name that is not a key (kept).
	must(t, os.WriteFile(filepath.Join(stage, k('a')+".incoming"), []byte("old"), 0o600))
	must(t, os.WriteFile(filepath.Join(stage, k('a')+".prepared"), []byte("digest"), 0o600))
	must(t, os.WriteFile(filepath.Join(stage, k('b')+".incoming"), []byte("no receipt"), 0o600))
	outside := filepath.Join(x.b.s.Config.StateDir, "outside")
	must(t, os.WriteFile(outside, []byte("not ours"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(stage, k('c')+".incoming")))
	must(t, os.WriteFile(filepath.Join(stage, k('c')+".prepared"), []byte("digest"), 0o600))
	must(t, os.WriteFile(filepath.Join(stage, k('d')+".incoming"), []byte("receipt is a link"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(stage, k('d')+".prepared")))
	must(t, os.Link(outside, filepath.Join(stage, k('e')+".incoming")))
	must(t, os.WriteFile(filepath.Join(stage, k('e')+".prepared"), []byte("digest"), 0o600))
	must(t, os.WriteFile(filepath.Join(stage, k('f')+".incoming"), []byte("keep"), 0o600))
	must(t, os.Link(outside, filepath.Join(stage, k('f')+".prepared")))
	must(t, os.WriteFile(filepath.Join(stage, "other.incoming"), []byte("x"), 0o600))
	must(t, os.WriteFile(filepath.Join(stage, "other.prepared"), []byte("x"), 0o600))

	must(t, x.move())
	if !x.b.s.ledger().MayStart(x.workload) || x.a.s.ledger().MayStart(x.workload) {
		t.Fatal("the move did not pass ownership")
	}
	key := x.key(t)
	if exists(filepath.Join(stage, key+".incoming")) || !exists(filepath.Join(stage, key+".prepared")) {
		t.Fatal("after the move: the received archive must be gone and its receipt kept")
	}
	if exists(filepath.Join(stage, k('a')+".incoming")) {
		t.Fatal("an older received archive with its receipt was kept")
	}
	for _, kept := range []string{k('b') + ".incoming", k('c') + ".incoming", k('d') + ".incoming", k('e') + ".incoming", k('f') + ".incoming", "other.incoming", k('a') + ".prepared"} {
		if !exists(filepath.Join(stage, kept)) {
			t.Fatalf("%s was deleted", kept)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "not ours" {
		t.Fatal("a link's target was changed")
	}
	if st, err := os.Lstat(filepath.Join(stage, k('c')+".incoming")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link named like an archive was not left as it was")
	}
}

// A deletion that fails changes nothing about the move; it is logged, and
// the archive stays until a later step deletes it.
func TestReceivedArchiveDeletionFailureDoesNotFailTheMove(t *testing.T) {
	x := newReceivedBox(t)
	var logged bytes.Buffer
	x.b.s.Log = slog.New(slog.NewTextHandler(&logged, nil))
	x.b.s.unlinkReceived = func(int, string) error { return errors.New("injected unlink failure") }
	must(t, x.move())
	if !x.b.s.ledger().MayStart(x.workload) || x.a.s.ledger().MayStart(x.workload) {
		t.Fatal("the move did not pass ownership")
	}
	key := x.key(t)
	if !exists(filepath.Join(x.stage(), key+".incoming")) {
		t.Fatal("the archive is gone although its deletion failed")
	}
	if !strings.Contains(logged.String(), "received archive kept") || !strings.Contains(logged.String(), "injected unlink failure") {
		t.Fatalf("the failure was not logged: %q", logged.String())
	}
}

// A crash after the receipt and before the deletion (simulated by a failed
// deletion at prepare) and a lost activation: resuming the move completes
// it, and the leftover archive goes away.
func TestReceivedArchiveLeftoverGoesOnResume(t *testing.T) {
	x := newReceivedBox(t)
	x.failActivate = 1
	x.b.s.unlinkReceived = func(int, string) error { return errors.New("crashed before the deletion") }
	if err := x.move(); err == nil || !strings.Contains(err.Error(), "injected lost activation") {
		t.Fatalf("first run: %v", err)
	}
	key := x.key(t)
	if !exists(filepath.Join(x.stage(), key+".incoming")) || !exists(filepath.Join(x.stage(), key+".prepared")) {
		t.Fatal("the simulated crash should leave the archive and its receipt")
	}
	if x.b.s.ledger().MayStart(x.workload) && x.a.s.ledger().MayStart(x.workload) {
		t.Fatal("both servers may start the workload")
	}
	x.b.s.unlinkReceived = nil
	must(t, x.move())
	if !x.b.s.ledger().MayStart(x.workload) || x.a.s.ledger().MayStart(x.workload) {
		t.Fatal("the resumed move did not pass ownership")
	}
	if exists(filepath.Join(x.stage(), key+".incoming")) || !exists(filepath.Join(x.stage(), key+".prepared")) {
		t.Fatal("after the resumed move: the leftover archive must be gone and its receipt kept")
	}
}
