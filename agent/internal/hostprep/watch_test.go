package hostprep

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

type watchNative struct {
	req              Request
	f                Facts
	snapshot         BridgeSnapshot
	original         Receipt
	edit             func(*BridgeCheck)
	fail             error
	mu               sync.Mutex
	receipt          Receipt
	changed, closed  bool
	staged, restores int
}

func watchFixture(t *testing.T, op Operation) (*watchNative, BridgeWatch) {
	t.Helper()
	req, f := fixture(op)
	view, proof, _ := Evaluate(req, f)
	r := Receipt{ID: uuid.NewString(), Node: f.Node, Actor: "mos-admin/local-operator", Operation: op, Proof: proof, Target: Target(req, view.Identity), State: Applying}
	n := &watchNative{req: req, f: f, snapshot: BridgeSnapshot{f.Boot, f.Revision, strings.Repeat("b", 64)}, original: r, receipt: r}
	dir := filepath.Join(testutil.TempDir(t), "watch")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return n, BridgeWatch{dir, n, n}
}

func (n *watchNative) LatestHost(ctx context.Context) (Receipt, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.receipt, ctx.Err()
}
func (n *watchNative) ReserveHost(context.Context, Receipt, string) error {
	panic("unexpected reservation")
}
func (n *watchNative) AdvanceHost(_ context.Context, r Receipt, state State) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.receipt != r || !r.Allows(state) {
		return ErrJournal
	}
	n.receipt.State = state
	return nil
}
func (n *watchNative) Prepare(context.Context, Receipt, Request) (Facts, BridgeSnapshot, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.staged++
	return n.f, n.snapshot, nil
}
func (n *watchNative) submit() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || n.changed || n.staged != 1 {
		return false
	}
	n.changed = true
	return true
}
func (n *watchNative) Check(ctx context.Context, r Receipt, s BridgeSnapshot) (BridgeCheck, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := BridgeCheck{Boot: n.f.Boot, Revision: s.After, Effects: Result{ID: r.ID, Node: r.Node, Target: r.Target,
		Management: true, Peer: true, Storage: true, Segment: true, RollbackArmed: true}}
	if !n.changed {
		c.Revision = s.Before
	}
	if n.closed {
		c.Effects.Settled = true
		c.Effects.OriginalRestored = true
		c.Effects.RollbackArmed = false
	}
	if n.edit != nil {
		n.edit(&c)
	}
	return c, ctx.Err()
}
func (n *watchNative) Revert(ctx context.Context, r Receipt, s BridgeSnapshot) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if watchBinding(n.original) != watchBinding(r) || n.snapshot != s || ctx.Err() != nil {
		return ErrChanged
	}
	if n.fail != nil {
		return n.fail
	}
	if !n.closed {
		n.restores++
	}
	n.closed = true
	n.changed = false
	return nil
}

func startWatch(t *testing.T, w BridgeWatch, n *watchNative, span time.Duration) (*BridgeWindow, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ready := make(chan *BridgeWindow)
	finished := make(chan error, 1)
	go func() { finished <- w.run(ctx, n.original, n.req, ready, span) }()
	select {
	case win := <-ready:
		return win, cancel, finished
	case err := <-finished:
		t.Fatal("failed to arm", err)
	case <-time.After(4 * time.Second):
		t.Fatal("no readiness")
	}
	return nil, nil, nil
}
func waitForWatch(t *testing.T, finished <-chan error, want error) {
	t.Helper()
	select {
	case err := <-finished:
		if err != want {
			t.Fatal("watch result", err, "want", want)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("watch did not finish")
	}
}

func watchState(t *testing.T, w BridgeWatch, want string) {
	t.Helper()
	files, err := openWatch(w.Directory)
	if err != nil {
		t.Fatal(err)
	}
	defer files.dir.Close()
	_, state, err := files.state()
	if err != nil || state != want {
		t.Fatal("watch record", state, err, "want", want)
	}
}

func TestBridgeWatchConfirmation(t *testing.T) {
	for _, op := range []Operation{Bridge, UntaggedBridge} {
		t.Run(string(op), func(t *testing.T) {
			n, w := watchFixture(t, op)
			win, _, done := startWatch(t, w, n, time.Minute)
			b, err := os.ReadFile(filepath.Join(w.Directory, watchArmed))
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{n.original.Actor, n.req.Network.Port, n.req.Network.Bridge, n.f.Link.MAC, n.req.Network.Segment, n.original.ID} {
				if bytes.Contains(b, []byte(private)) {
					t.Fatal("private field in watch")
				}
			}
			if err := w.Recover(t.Context(), n.original); err != ErrJournal {
				t.Fatal("preempted live watch", err)
			}
			if !n.submit() {
				t.Fatal("no reservation")
			}
			r := n.original
			r.State = Confirming
			if win.ConfirmNetwork(t.Context(), r) != ErrChanged {
				t.Fatal("kept without confirming transition")
			}
			if n.AdvanceHost(t.Context(), n.original, Confirming) != nil {
				t.Fatal("advance")
			}
			if err := win.ConfirmNetwork(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			waitForWatch(t, done, nil)
			watchState(t, w, watchKept)
			if win.ConfirmNetwork(t.Context(), r) == nil || w.Recover(t.Context(), r) != nil || !n.changed || n.restores != 0 {
				t.Fatal("confirmed record replayed or reverted")
			}
			if w.Run(t.Context(), r, n.req, make(chan *BridgeWindow)) != ErrChanged {
				t.Fatal("rearmed confirmation")
			}
		})
	}
}

func TestBridgeWatchRestores(t *testing.T) {
	for _, why := range []string{"deadline", "service-exit", "never-submitted", "lost-reply", "stalled-client"} {
		t.Run(why, func(t *testing.T) {
			n, w := watchFixture(t, Bridge)
			if why == "stalled-client" {
				if err := w.run(t.Context(), n.original, n.req, make(chan *BridgeWindow), 55*time.Millisecond); err != nil {
					t.Fatal(err)
				}
			} else {
				span := time.Minute
				if why == "deadline" {
					span = 350 * time.Millisecond
				}
				if why == "lost-reply" {
					n.fail = errors.New("private failure")
				}
				win, cancel, done := startWatch(t, w, n, span)
				if why != "never-submitted" && !n.submit() {
					t.Fatal("not submitted")
				}
				if why != "deadline" {
					cancel()
				}
				if why == "lost-reply" {
					waitForWatch(t, done, ErrUncertain)
					watchState(t, w, watchArmed)
					n.fail = nil
					if w.Recover(t.Context(), n.original) != nil {
						t.Fatal("lost recovery")
					}
				} else {
					waitForWatch(t, done, nil)
				}
				select {
				case <-win.Done():
				default:
					t.Fatal("open window")
				}
			}
			watchState(t, w, watchUndone)
			if w.Recover(t.Context(), n.original) != nil || n.changed || n.restores != 1 || n.submit() {
				t.Fatal("repeated or left a reservation live")
			}
			if w.Run(t.Context(), n.original, n.req, make(chan *BridgeWindow)) != ErrJournal || n.staged != 1 {
				t.Fatal("rearmed after undo")
			}
		})
	}
}

func TestBridgeWatchRejectsConfirmationDrift(t *testing.T) {
	for name, edit := range map[string]func(*BridgeCheck){
		"boot":       func(v *BridgeCheck) { v.Boot = uuid.NewString() },
		"target":     func(v *BridgeCheck) { v.Effects.Target = strings.Repeat("8", 64) },
		"revision":   func(v *BridgeCheck) { v.Revision = strings.Repeat("9", 64) },
		"operation":  func(v *BridgeCheck) { v.Effects.ID = uuid.NewString() },
		"management": func(v *BridgeCheck) { v.Effects.Management = false },
		"storage":    func(v *BridgeCheck) { v.Effects.Storage = false },
		"peer":       func(v *BridgeCheck) { v.Effects.Peer = false },
		"segment":    func(v *BridgeCheck) { v.Effects.Segment = false },
		"rollback":   func(v *BridgeCheck) { v.Effects.RollbackArmed = false },
		"final":      func(v *BridgeCheck) { v.Effects.Confirmed = true },
		"mixed":      func(v *BridgeCheck) { v.Effects.Registered = true },
	} {
		t.Run(name, func(t *testing.T) {
			n, w := watchFixture(t, UntaggedBridge)
			win, cancel, done := startWatch(t, w, n, time.Minute)
			if !n.submit() || n.AdvanceHost(t.Context(), n.original, Confirming) != nil {
				t.Fatal("apply")
			}
			n.mu.Lock()
			n.edit = edit
			r := n.receipt
			n.mu.Unlock()
			if win.ConfirmNetwork(t.Context(), r) != ErrUncertain {
				t.Fatal("confirmed drifted change")
			}
			n.mu.Lock()
			n.edit = nil
			n.mu.Unlock()
			cancel()
			waitForWatch(t, done, nil)
			watchState(t, w, watchUndone)
		})
	}
}

func TestBridgeWatchNeverArmsChangedReview(t *testing.T) {
	for name, edit := range map[string]func(*watchNative){
		"node":        func(n *watchNative) { n.f.Node = uuid.NewString() },
		"new-boot":    func(n *watchNative) { n.snapshot.Boot = uuid.NewString() },
		"boot":        func(n *watchNative) { n.f.Boot = uuid.NewString(); n.snapshot.Boot = n.f.Boot },
		"result":      func(n *watchNative) { n.snapshot.After = n.snapshot.Before },
		"before":      func(n *watchNative) { n.snapshot.Before = strings.Repeat("4", 64) },
		"journal":     func(n *watchNative) { n.receipt.State = Inspect },
		"actor":       func(n *watchNative) { n.receipt.Actor = "mos-admin/replacement" },
		"shape":       func(n *watchNative) { n.req.Network.VLAN = 177 },
		"target":      func(n *watchNative) { n.original.Target = strings.Repeat("c", 64); n.receipt = n.original },
		"no-recovery": func(n *watchNative) { n.f.IndependentRecovery = false },
		"collision":   func(n *watchNative) { n.f.Link.NamesFree = false },
	} {
		t.Run(name, func(t *testing.T) {
			n, w := watchFixture(t, Bridge)
			edit(n)
			if err := w.run(t.Context(), n.original, n.req, make(chan *BridgeWindow), time.Millisecond); err != ErrChanged {
				t.Fatal(err)
			}
			watchState(t, w, "")
		})
	}
}

func TestBridgeWatchPreservesUnverifiedState(t *testing.T) {
	for _, name := range []string{"open-directory", "alias", "widen", "partial", "copy", "conflict", "replacement", "other-operation", "unverified-restore"} {
		t.Run(name, func(t *testing.T) {
			n, w := watchFixture(t, Bridge)
			if name == "open-directory" {
				if os.Chmod(w.Directory, 0755) != nil {
					t.Fatal("mode")
				}
				if w.Run(t.Context(), n.original, n.req, make(chan *BridgeWindow)) != ErrJournal || n.staged != 0 {
					t.Fatal("unsafe store")
				}
				return
			}
			n.fail = ErrUncertain
			_, cancel, done := startWatch(t, w, n, time.Minute)
			if !n.submit() {
				t.Fatal("submit")
			}
			cancel()
			waitForWatch(t, done, ErrUncertain)
			n.fail = nil
			r := n.original
			armed := filepath.Join(w.Directory, watchArmed)
			kept := filepath.Join(w.Directory, watchKept)
			b, err := os.ReadFile(armed)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "alias":
				err = os.Symlink(armed, kept)
			case "widen":
				err = os.Chmod(armed, 0644)
			case "partial":
				err = os.Truncate(armed, int64(len(b)/2))
			case "copy":
				err = os.WriteFile(kept, b, 0600)
			case "replacement":
				b[8] ^= 1
				err = os.WriteFile(armed, b, 0600)
			case "conflict":
				files, e := openWatch(w.Directory)
				if e != nil {
					t.Fatal(e)
				}
				a, _, e := files.state()
				if e != nil || files.write(watchKept, a) != nil || files.write(watchUndone, a) != nil {
					t.Fatal("state")
				}
				files.dir.Close()
			case "other-operation":
				r.ID = uuid.NewString()
			case "unverified-restore":
				n.edit = func(v *BridgeCheck) { v.Effects.Storage = false }
				if w.Recover(t.Context(), r) != ErrUncertain {
					t.Fatal("declared restored without independent paths")
				}
				watchState(t, w, watchArmed)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if w.Recover(t.Context(), r) != ErrJournal || !n.changed || n.restores != 0 {
				t.Fatal("unsafe recovery")
			}
		})
	}
}

// The test driver presents the same methods as the host engine. Its
// native state is isolated. Approval and reconciliation use the engine.
type guardedTestDriver struct {
	*watchNative
	supervisor BridgeWatch
	window     *BridgeWindow
	t          *testing.T
	lost       string
	cancel     context.CancelFunc
	finished   <-chan error
}

func (g *guardedTestDriver) ReserveHost(ctx context.Context, r Receipt, prev string) error {
	if g.receipt.ID != "" || prev != "" || !r.Valid() || r.State != Reviewing {
		return ErrBusy
	}
	g.receipt = r
	return ctx.Err()
}
func (g *guardedTestDriver) Observe(ctx context.Context, req Request) (Facts, error) {
	return g.f, ctx.Err()
}
func (g *guardedTestDriver) ApplyHost(ctx context.Context, r Receipt, req Request) error {
	g.original = r
	g.window, g.cancel, g.finished = startWatch(g.t, g.supervisor, g.watchNative, time.Minute)
	if !g.window.live() || !g.submit() {
		return ErrChanged
	}
	if g.lost == "submission" {
		g.cancel()
		return ErrUncertain
	}
	return nil
}
func (g *guardedTestDriver) ConfirmNetwork(ctx context.Context, r Receipt) error {
	if err := g.window.ConfirmNetwork(ctx, r); err != nil {
		return err
	}
	g.mu.Lock()
	g.edit = func(v *BridgeCheck) {
		v.Effects.Settled = true
		v.Effects.RollbackArmed = false
		v.Effects.Confirmed = true
	}
	g.mu.Unlock()
	if g.lost == "confirmation" {
		return ErrUncertain
	}
	return nil
}
func (g *guardedTestDriver) InspectHost(ctx context.Context, r Receipt) (Result, error) {
	if g.window != nil && g.window.live() {
		c, err := g.Check(ctx, r, g.snapshot)
		return c.Effects, err
	}
	return g.supervisor.InspectHost(ctx, r)
}
func TestBridgeWatchEngineRecovery(t *testing.T) {
	for _, loss := range []string{"none", "submission", "confirmation"} {
		t.Run(loss, func(t *testing.T) {
			n, w := watchFixture(t, Bridge)
			r := n.original
			n.receipt = Receipt{}
			g := &guardedTestDriver{watchNative: n, supervisor: w, t: t, lost: loss}
			e := Engine{Driver: g, Journal: g, Current: func(context.Context, string) bool { return true }}
			got, err := e.Submit(t.Context(), r.Node, r.Actor, n.req, r.Proof, "", "")
			if g.window == nil {
				t.Fatal("not armed", err)
			}
			waitForWatch(t, g.finished, nil)
			if loss == "none" {
				if err != nil || got.State != Applied {
					t.Fatal(got, err)
				}
				return
			}
			if err != ErrUncertain || got.Final() {
				t.Fatal("accepted lost response")
			}
			g.window = nil
			want := Applied
			if loss == "submission" {
				want = Restored
			}
			originalEdit := n.edit
			n.edit = func(v *BridgeCheck) { v.Revision = strings.Repeat("4", 64) }
			if _, err := e.Reconcile(t.Context(), r.Node, got.ID); err != ErrUncertain {
				t.Fatal("record without native verification accepted")
			}
			n.edit = originalEdit
			if result, err := e.Reconcile(t.Context(), r.Node, got.ID); err != nil || result.State != want || n.staged != 1 {
				t.Fatal(result, err)
			}
		})
	}
}

type stalledProbe struct {
	*watchNative
	entered chan struct{}
	release chan struct{}
}

func (b *stalledProbe) Check(ctx context.Context, r Receipt, s BridgeSnapshot) (BridgeCheck, error) {
	if r.State == Confirming {
		close(b.entered)
		<-b.release
	}
	return b.watchNative.Check(ctx, r, s)
}
func TestBridgeWatchStalledHealthProbe(t *testing.T) {
	n, w := watchFixture(t, Bridge)
	blocked := &stalledProbe{n, make(chan struct{}), make(chan struct{})}
	w.Native = blocked
	window, cancel, finished := startWatch(t, w, n, time.Minute)
	if !n.submit() || n.AdvanceHost(t.Context(), n.original, Confirming) != nil {
		t.Fatal("apply")
	}
	r, _ := n.LatestHost(t.Context())
	voteDone := make(chan error, 1)
	go func() { voteDone <- window.ConfirmNetwork(t.Context(), r) }()
	select {
	case <-blocked.entered:
	case <-time.After(3 * time.Second):
		close(blocked.release)
		t.Fatal("probe did not run")
	}
	cancel()
	select {
	case err := <-finished:
		close(blocked.release)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		close(blocked.release)
		t.Fatal("probe blocked independent rollback")
	}
	waitForWatch(t, voteDone, ErrUncertain)
	watchState(t, w, watchUndone)
}
