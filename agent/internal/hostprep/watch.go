package hostprep

import (
	"context"
	"time"
)

// NetworkRollback is local to an independent supervisor. Prepare must
// durably stage the original settings and reserve the change without
// applying it. The provider must serialize all writers, including late
// completion of the initial submission. Check must examine this exact
// reservation, not just compare interface names or an HTTP result.
//
// Revert must fence future application of the reservation even if it has
// not started. Compare the snapshot again under that fence. Never overwrite
// another change. Leave the reservation blocked on any ambiguity. It must
// be possible to repeat Revert after a lost reply without reapplying.
// There is deliberately no submission or general host command here.
type NetworkRollback interface {
	Prepare(context.Context, Receipt, Request) (Facts, BridgeSnapshot, error)
	Check(context.Context, Receipt, BridgeSnapshot) (BridgeCheck, error)
	Revert(context.Context, Receipt, BridgeSnapshot) error
}

type BridgeCheck struct {
	Boot, Revision string
	Effects        Result
}

// BridgeWatch runs outside the requesting agent and the service that
// changes connectivity. The watch directory and snapshots must remain
// accessible without the affected links or the workload pool.
type BridgeWatch struct {
	Directory string
	Journal   Journal
	Native    NetworkRollback
}

type vote struct {
	ctx   context.Context
	reply chan error
}

// Only the original, live local control session may deliver a confirmation
// to this window. A restarted worker has no way to recreate one.
type BridgeWindow struct {
	watch   BridgeWatch
	record  watchRecord
	keep    chan vote
	done    chan struct{}
	expired <-chan struct{}
}

func (w BridgeWatch) latest(ctx context.Context, r Receipt) bool {
	if ctx.Err() != nil || w.Journal == nil || w.Native == nil {
		return false
	}
	current, err := w.Journal.LatestHost(ctx)
	return err == nil && r == current && ctx.Err() == nil
}

func (a watchRecord) live() bool {
	now, err := bootTime()
	return err == nil && now < a.Expires
}

func (w *BridgeWindow) Done() <-chan struct{} { return w.done }

func (w *BridgeWindow) live() bool {
	select {
	case <-w.done:
		return false
	case <-w.expired:
		return false
	default:
		return w.record.live()
	}
}

// ConfirmNetwork requires the durable confirming transition and fresh
// independent evidence. A blocked check cannot hold up the watchdog.
func (w *BridgeWindow) ConfirmNetwork(ctx context.Context, r Receipt) error {
	if r.State != Confirming || watchBinding(r) != w.record.Binding || !w.live() ||
		!w.watch.latest(ctx, r) {
		return ErrChanged
	}
	s := w.record.Snapshot
	c, err := w.watch.Native.Check(ctx, r, s)
	v := c.Effects
	if err != nil || c.Boot != s.Boot || c.Revision != s.After ||
		!v.readyToConfirm(r) || !w.watch.latest(ctx, r) || !w.live() {
		return ErrUncertain
	}
	reply := make(chan error, 1)
	select {
	case <-ctx.Done():
		return ErrUncertain
	case <-w.done:
		return ErrChanged
	case w.keep <- vote{ctx, reply}:
	}
	select {
	case err := <-reply:
		if err == nil {
			// A successful reply must allow immediate inspection. Wait
			// until the supervisor has released its directory lock.
			select {
			case <-w.done:
			case <-ctx.Done():
				return ErrUncertain
			}
		}
		return err
	case <-ctx.Done():
		return ErrUncertain
	}
}

// Run must be started by the independent service. The caller supplies
// its service lifetime, never the browser request. A cancelled service,
// a lost timer or an unconfirmed deadline invokes independent restoration.
// The client must not submit until ready, and can only use a live native
// reservation. A stale ready notification cannot reopen a reverted one.
func (w BridgeWatch) Run(ctx context.Context, r Receipt, req Request, ready chan<- *BridgeWindow) error {
	return w.run(ctx, r, req, ready, 2*time.Minute)
}

func (w BridgeWatch) run(ctx context.Context, r Receipt, req Request, ready chan<- *BridgeWindow, span time.Duration) error {
	binding := watchBinding(r)
	if binding == "" || r.State != Applying || !req.Valid() || r.Operation != req.Operation || ready == nil || cap(ready) != 0 ||
		!w.latest(ctx, r) {
		return ErrChanged
	}
	done := make(chan struct{})
	defer close(done)
	files, err := openWatch(w.Directory)
	if err != nil {
		return err
	}
	defer files.dir.Close()
	if _, state, err := files.state(); err != nil || state != "" {
		return ErrJournal
	}
	// Own an immutable copy of the request for the final native review.
	n := *req.Network
	req.Network = &n
	facts, snapshot, err := w.Native.Prepare(ctx, r, req)
	view, proof, reviewErr := Evaluate(req, facts)
	if err != nil || reviewErr != nil || !snapshot.valid() || facts.Node != r.Node ||
		snapshot.Boot != facts.Boot || snapshot.Before != facts.Revision ||
		proof != r.Proof || Target(req, view.Identity) != r.Target || !w.latest(ctx, r) {
		return ErrChanged
	}
	timer, expires, err := deadlineTimer(span)
	if err != nil {
		return err
	}
	expired := make(chan struct{})
	go func() {
		var buf [8]byte
		_, _ = timer.Read(buf[:])
		close(expired)
	}()
	defer func() { timer.Close(); <-expired }()
	a := watchRecord{1, binding, snapshot, expires}
	if files.write(watchArmed, a) != nil {
		return ErrJournal
	}
	window := &BridgeWindow{w, a, make(chan vote), done, expired}
	if w.latest(ctx, r) && window.live() {
		select {
		case ready <- window:
			select {
			case v := <-window.keep:
				current, state, err := files.state()
				if err != nil || current != a || state != watchArmed {
					v.reply <- ErrJournal
					return ErrJournal
				}
				if ctx.Err() == nil && v.ctx.Err() == nil && window.live() {
					// The last deadline check is the decision point. If the
					// write is uncertain, do not choose a second outcome.
					err := files.write(watchKept, a)
					v.reply <- err
					return err
				}
				v.reply <- ErrUncertain
			case <-expired:
			case <-ctx.Done():
			}
		case <-expired:
		case <-ctx.Done():
		}
	}
	return w.restore(files, r, a)
}

// Restore from the independent snapshot even when the browser, the
// journal, or the MOS session is unavailable. Do not send another apply.
func (w BridgeWatch) restore(files *watchFiles, r Receipt, a watchRecord) error {
	current, state, err := files.state()
	if err != nil || state != watchArmed || current != a {
		return ErrJournal
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if w.Native.Revert(ctx, r, a.Snapshot) != nil {
		return ErrUncertain
	}
	c, err := w.Native.Check(ctx, r, a.Snapshot)
	if err != nil || ctx.Err() != nil || !canonicalID(c.Boot) || c.Revision != a.Snapshot.Before ||
		c.Effects.outcome(r) != Restored {
		return ErrUncertain
	}
	return files.write(watchUndone, a)
}

// Recover is only for the separate supervisor on restart. A definitive
// decision is never changed. A pending window is forfeited, even before
// its deadline. Normal administrator inspection still uses Reconcile.
func (w BridgeWatch) Recover(ctx context.Context, r Receipt) error {
	binding := watchBinding(r)
	if binding == "" || w.Native == nil || ctx.Err() != nil {
		return ErrChanged
	}
	files, err := openWatch(w.Directory)
	if err != nil {
		return err
	}
	defer files.dir.Close()
	a, state, err := files.state()
	if err != nil || a.Binding != binding {
		return ErrJournal
	}
	switch state {
	case watchArmed:
		return w.restore(files, r, a)
	case watchKept:
		if r.State != Confirming {
			return ErrUncertain
		}
	case watchUndone:
	default:
		return ErrJournal
	}
	return nil
}

// InspectHost is the read-only side of reconciliation after the supervisor
// has exited. A marker alone cannot establish that MOS kept or undid the
// change. Conversely a native success alone cannot release the hold.
func (w BridgeWatch) InspectHost(ctx context.Context, r Receipt) (Result, error) {
	binding := watchBinding(r)
	if binding == "" || !w.latest(ctx, r) {
		return Result{}, ErrChanged
	}
	files, err := openWatch(w.Directory)
	if err != nil {
		return Result{}, ErrJournal
	}
	defer files.dir.Close()
	a, state, err := files.state()
	if err != nil || a.Binding != binding {
		return Result{}, ErrJournal
	}
	var want State
	var revision string
	switch state {
	case watchKept:
		if r.State != Confirming {
			return Result{}, ErrUncertain
		}
		want, revision = Applied, a.Snapshot.After
	case watchUndone:
		want, revision = Restored, a.Snapshot.Before
	default:
		return Result{}, ErrUncertain
	}
	// A slow probe must not take the rollback lock away from a pending
	// operation. Only final markers reach the probe.
	check, err := w.Native.Check(ctx, r, a.Snapshot)
	if err != nil || !canonicalID(check.Boot) || check.Revision != revision || check.Effects.outcome(r) != want || !w.latest(ctx, r) {
		return Result{}, ErrUncertain
	}
	again, final, err := files.state()
	if err != nil || again != a || final != state || ctx.Err() != nil {
		return Result{}, ErrJournal
	}
	return check.Effects, nil
}
