package vmguard

import (
	"context"
	"os"
	"sync/atomic"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// LiveRequest comes from the trusted local task. The session bounds a
// pending confirmation. A restarted worker must authenticate the same
// principal and task. Active must recheck the current administrator and
// worker without reentering the ledger or waiting for a remote peer.
type LiveRequest struct {
	Task, Principal string                                                           `json:"-"`
	Session         uint64                                                           `json:"-"`
	Review          [32]byte                                                         `json:"-"`
	Active          func(context.Context, string, string, migration.LiveOrder) error `json:"-"`
}

type LiveReview struct {
	agreement LiveAgreement
	order     migration.LiveOrder
	store     decisionStore
	value     [32]byte
	before    decision
	session   uint64
	expires   time.Time
	used      *atomic.Bool
}

func (LiveRequest) String() string     { return "[local live VM request]" }
func (q LiveRequest) GoString() string { return q.String() }
func (LiveReview) String() string      { return "[pending live VM review]" }
func (r LiveReview) GoString() string  { return r.String() }

func (a LiveAgreement) placed(ctx context.Context, o migration.LiveOrder) bool {
	if o.Proposal != a.proposal {
		return false
	}
	if a.sender != nil {
		value, err := a.sender.Measure(ctx, a.proposal)
		return err == nil && value == o.From
	}
	if a.receiver == nil {
		return false
	}
	value, err := a.receiver.Measure(ctx, a.proposal)
	return err == nil && value == o.To
}

// ReviewLive only accepts an order completed locally over the authenticated
// proposal connection. A review cannot be created from a saved identifier.
func (a LiveAgreement) ReviewLive(ctx context.Context, q LiveRequest) (LiveReview, error) {
	var none LiveReview
	if q.Session == 0 || a.agreed == nil || ctx.Err() != nil {
		return none, ErrTransfer
	}
	entry := a.agreed.Load()
	if entry == nil {
		return none, ErrTransfer
	}
	s, err := a.storage()
	if err != nil {
		return none, ErrTransfer
	}
	_, value, err := a.snapshotLive(ctx, q, *entry, s)
	if err != nil || !a.placed(ctx, *entry) {
		return none, ErrTransfer
	}
	before, err := s.store.current()
	// Withdrawal ends this request. Never let a delayed review reopen it.
	if err != nil || before.revision != ([32]byte{}) && before.value == ([32]byte{}) || ctx.Err() != nil {
		return none, ErrTransfer
	}
	return LiveReview{a, *entry, s.store, value, before, q.Session, time.Now().Add(5 * time.Minute), new(atomic.Bool)}, nil
}

func (r LiveReview) fresh(ctx context.Context, q LiveRequest) (liveStorage, recordedLiveOrder, error) {
	var none liveStorage
	if q.Session != r.session || !time.Now().Before(r.expires) || ctx.Err() != nil {
		return none, recordedLiveOrder{}, ErrTransfer
	}
	a := r.agreement
	s, err := a.storage()
	if err != nil {
		return none, recordedLiveOrder{}, ErrTransfer
	}
	record, value, err := a.snapshotLive(ctx, q, r.order, s)
	if err != nil || value != r.value || !a.placed(ctx, r.order) {
		return none, recordedLiveOrder{}, ErrTransfer
	}
	before, err := s.store.current()
	if err != nil || before != r.before || !time.Now().Before(r.expires) || ctx.Err() != nil {
		return none, recordedLiveOrder{}, ErrTransfer
	}
	return s, record, nil
}

func (r LiveReview) Recheck(ctx context.Context, q LiveRequest) error {
	if r.used == nil || r.used.Load() {
		return ErrTransfer
	}
	if _, _, err := r.fresh(ctx, q); err != nil || r.used.Load() {
		return ErrTransfer
	}
	return nil
}

// Confirm publishes an immutable order followed by the local decision.
// The first alone never authorizes a move. Save the resulting revision
// with this task. A different task or order requires a new request.
func (r LiveReview) Confirm(ctx context.Context, q LiveRequest) ([32]byte, error) {
	var none [32]byte
	if r.used == nil || r.used.Swap(true) {
		return none, ErrTransfer
	}
	a := r.agreement
	s, record, err := r.fresh(ctx, q)
	if err != nil {
		return none, ErrTransfer
	}
	dir, _, err := s.store.open()
	if err != nil {
		return none, ErrTransfer
	}
	defer dir.Close()
	if s.records.publishRecord(ctx, dir, a.recordName(), liveOrderProtocol, record, false) != nil {
		return none, ErrTransfer
	}
	o, got, err := a.readLive(s, dir)
	if err != nil || o != r.order || got != record {
		return none, ErrTransfer
	}
	_, value, err := a.snapshotLive(ctx, q, o, s)
	if err != nil || value != r.value || !time.Now().Before(r.expires) || ctx.Err() != nil {
		return none, ErrTransfer
	}
	next, err := s.store.replace(r.before, value)
	if err != nil {
		return none, ErrTransfer
	}
	if _, err := a.loadLive(ctx, q, next.revision); err != nil || !time.Now().Before(r.expires) {
		_, _ = s.store.replace(next, none)
		return none, ErrTransfer
	}
	return next.revision, nil
}

// Withdrawal is local. It remains possible after loss of a peer grant
// and can never remove a replacement decision.
func (r LiveReview) Withdraw(revision [32]byte) error {
	if r.used == nil || revision == ([32]byte{}) {
		return ErrTransfer
	}
	_, err := r.store.replace(decision{r.value, revision}, [32]byte{})
	return err
}

func (a LiveAgreement) loadLive(ctx context.Context, q LiveRequest, revision [32]byte) (migration.LiveOrder, error) {
	return a.withLiveDecision(ctx, q, revision, nil)
}

// An inspection uses the same held authority directory as the decision.
// Never follow a new path from the job or a replacement directory.
func (a LiveAgreement) withLiveDecision(ctx context.Context, q LiveRequest, revision [32]byte, inspect func(catalog, *os.File, migration.LiveOrder) error) (migration.LiveOrder, error) {
	var none migration.LiveOrder
	if ctx.Err() != nil || revision == ([32]byte{}) {
		return none, ErrTransfer
	}
	s, err := a.storage()
	if err != nil {
		return none, ErrTransfer
	}
	dir, _, err := s.store.open()
	if err != nil {
		return none, ErrTransfer
	}
	defer dir.Close()
	order, record, err := a.readLive(s, dir)
	if err != nil {
		return none, ErrTransfer
	}
	actual, value, err := a.snapshotLive(ctx, q, order, s)
	if err != nil || actual != record {
		return none, ErrTransfer
	}
	got, err := s.store.current()
	if err != nil || got != (decision{value, revision}) || ctx.Err() != nil {
		return none, ErrTransfer
	}
	if inspect != nil && inspect(s.records.layout, dir, order) != nil {
		return none, ErrTransfer
	}
	return order, nil
}

// ResumeLive reopens only the protected decision for the current task.
// A separate observation still guards every attempt to offer or reserve.
// Opening a channel cannot replay a native dispatch.
func (a LiveAgreement) ResumeLive(ctx context.Context, q LiveRequest, revision [32]byte) (LiveOperation, error) {
	order, err := a.loadLive(ctx, q, revision)
	if err != nil {
		return LiveOperation{}, ErrTransfer
	}
	op, err := a.authorize(ctx, order, func(ctx context.Context, o migration.LiveOrder) error {
		current, err := a.loadLive(ctx, q, revision)
		if err != nil || current != order || current != o {
			return ErrTransfer
		}
		return nil
	})
	if err != nil {
		return LiveOperation{}, ErrTransfer
	}
	op.ledger = a.liveLedger(q, revision, order, op.channel.Plan)
	return op, nil
}

// WithdrawLive is the local restart path. The original peer may have
// disappeared or lost access. No paired connection, new agreement,
// authority change or guest observation is necessary for denial.
func (s LiveSender) WithdrawLive(ctx context.Context, p migration.LiveProposal, q LiveRequest, revision [32]byte) error {
	return (LiveAgreement{sender: &s, proposal: p}).revoke(ctx, q, revision)
}

func (r LiveReceiver) WithdrawLive(ctx context.Context, p migration.LiveProposal, q LiveRequest, revision [32]byte) error {
	return (LiveAgreement{receiver: &r, proposal: p}).revoke(ctx, q, revision)
}

func (a LiveAgreement) revoke(ctx context.Context, q LiveRequest, revision [32]byte) error {
	if ctx.Err() != nil || revision == ([32]byte{}) {
		return ErrTransfer
	}
	s, err := a.storage()
	if err != nil {
		return ErrTransfer
	}
	dir, _, err := s.store.open()
	if err != nil {
		return ErrTransfer
	}
	defer dir.Close()
	order, record, err := a.readLive(s, dir)
	if err != nil {
		return ErrTransfer
	}
	qualification, ok := digest32(record.Qualification)
	if !ok {
		return ErrTransfer
	}
	a.qualification = qualification
	current, value, err := a.localDecision(ctx, q, order, s)
	if err != nil || current != record || ctx.Err() != nil {
		return ErrTransfer
	}
	_, err = s.store.replace(decision{value, revision}, [32]byte{})
	return err
}

// ConfirmHeld recovers a lost confirmation reply only at the explicit
// request of the local administrator. The task must still be held. Its
// original placement must remain available on this host. Do not create
// another decision or accept an order file as proof of approval.
func (a LiveAgreement) ConfirmHeld(ctx context.Context, q LiveRequest) ([32]byte, error) {
	var none [32]byte
	if q.Session == 0 || ctx.Err() != nil {
		return none, ErrTransfer
	}
	store, err := a.storage()
	if err != nil {
		return none, ErrTransfer
	}
	decision, err := store.store.current()
	if err != nil || decision.value == none || decision.revision == none {
		return none, ErrTransfer
	}
	order, err := a.loadLive(ctx, q, decision.revision)
	if err != nil || !a.placed(ctx, order) {
		return none, ErrTransfer
	}
	now, err := a.loadLive(ctx, q, decision.revision)
	if err != nil || order != now || ctx.Err() != nil {
		return none, ErrTransfer
	}
	return decision.revision, nil
}
