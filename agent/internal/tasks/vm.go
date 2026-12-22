package tasks

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync/atomic"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

const MoveStoppedVM = "move-stopped-vm"

var ErrVMTask = errors.New("could not verify the stopped VM task on this server")

// StoppedVM is private input to one local worker. Its two endpoints have
// different revisions, actor checks and local task IDs, but must preserve
// the dashboard's original request ID. The payload has no filesystem path,
// login, free-text name, native command or guest configuration.
type StoppedVM struct {
	Node, Principal, AccessReview string               `json:"-"`
	Order                         vmguard.StoppedOrder `json:"-"`
	Revision                      [32]byte             `json:"-"`
}

func (StoppedVM) String() string     { return "[private stopped VM task]" }
func (j StoppedVM) GoString() string { return j.String() }

type vmInput struct {
	Version                                           int
	Operation                                         string `json:"operation"`
	Node, Principal, AccessReview, Request, Initiator string
	Offer                                             vmguard.DiskOffer
	From, To, Revision                                [32]byte
}

func (vmInput) String() string     { return "[private stopped VM input]" }
func (j vmInput) GoString() string { return j.String() }

func hashID(s string) bool {
	if len(s) != 64 {
		return false
	}
	var h [32]byte
	_, err := hex.Decode(h[:], []byte(s))
	return err == nil && h != ([32]byte{}) && hex.EncodeToString(h[:]) == s
}

func (j StoppedVM) actor() string {
	if j.Order.Initiator == j.Node {
		return "local-administrator"
	}
	return j.Order.Initiator
}

func (j StoppedVM) payload() (string, error) {
	o := j.Order
	g, m := o.Offer.Grant, o.Offer.Manifest
	intent := g
	intent.Digest = ""
	if !intent.ValidVMIntent() || !hashID(g.Digest) || !hashID(m.SHA256) || m.Length < 512 || m.Length%512 != 0 || m.Length >= 1<<53 ||
		j.Node != g.Source && j.Node != g.Destination || !hashID(j.Principal) || j.Revision == ([32]byte{}) ||
		!inputServer.MatchString(o.Initiator) || !inputServer.MatchString(o.Request) || o.Initiator == uuid.Nil.String() || o.Request == uuid.Nil.String() ||
		o.Initiator == j.Node && j.AccessReview != "" || o.Initiator != j.Node && !hashID(j.AccessReview) ||
		o.From == ([32]byte{}) || o.To == ([32]byte{}) || o.From == o.To {
		return "", ErrVMTask
	}
	raw, err := json.Marshal(vmInput{1, MoveStoppedVM, j.Node, j.Principal, j.AccessReview, o.Request, o.Initiator, o.Offer, o.From, o.To, j.Revision})
	if err != nil {
		return "", ErrVMTask
	}
	return string(raw), nil
}

// Re-encode and compare the complete input. Reject partial, ambiguous,
// unknown and noncanonical representations before dispatch or restart.
func stoppedInput(raw string) (StoppedVM, error) {
	var v vmInput
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &v) != nil {
		return StoppedVM{}, ErrVMTask
	}
	order := vmguard.StoppedOrder{Request: v.Request, Initiator: v.Initiator, Offer: v.Offer, From: v.From, To: v.To}
	j := StoppedVM{v.Node, v.Principal, v.AccessReview, order, v.Revision}
	expected, err := j.payload()
	if err != nil || expected != raw {
		return StoppedVM{}, ErrVMTask
	}
	return j, nil
}

func (s *Service) EnqueueStoppedVM(ctx context.Context, j StoppedVM) (Task, error) {
	raw, err := j.payload()
	if err != nil || s == nil || ctx.Err() != nil {
		return Task{}, ErrVMTask
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return Task{}, ErrVMTask
	}
	t, err := s.db.submit(j.actor(), j.Order.Request, MoveStoppedVM, raw)
	if errors.Is(err, ErrConflict) {
		return Task{}, ErrConflict
	}
	if err != nil || !s.anchor.Mounted() {
		return Task{}, ErrVMTask
	}
	s.signal()
	return t, nil
}

type vmRunKey struct{}
type vmRun struct {
	store  *Store
	task   string
	live   context.Context
	result *atomic.Pointer[liveResult]
}

// FindStoppedVM resolves an uncertain submission before ever replacing
// the local decision. It can return status, never the saved revision.
func (s *Service) FindStoppedVM(ctx context.Context, j StoppedVM) (Task, bool, error) {
	if s == nil || ctx.Err() != nil {
		return Task{}, false, ErrVMTask
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return Task{}, false, ErrVMTask
	}
	var t Task
	var raw string
	err := s.db.db.QueryRowContext(ctx, `SELECT t.id,t.request_id,t.actor,t.operation,t.state,
		t.progress,t.created,t.updated,i.payload FROM tasks t LEFT JOIN inputs i ON i.task=t.id
		WHERE t.actor=? AND t.request_id=?`, j.actor(), j.Order.Request).Scan(&t.ID, &t.RequestID, &t.Actor, &t.Operation, &t.State, &t.Progress, &t.Created, &t.Updated, &raw)
	if !s.anchor.Mounted() || ctx.Err() != nil {
		return Task{}, false, ErrVMTask
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, ErrVMTask
	}
	prev, err := stoppedInput(raw)
	prev.Revision = [32]byte{}
	if err != nil || t.Operation != MoveStoppedVM || j != prev {
		return Task{}, false, ErrConflict
	}
	return t, true, nil
}

// A restart or retry creates a new worker lifetime, even when all the
// durable inputs are identical. Never let a retained callback from an
// earlier invocation regain access when this task returns to running.
func vmContext(ctx context.Context, store *Store, id string) (context.Context, context.CancelFunc) {
	live, stop := context.WithCancel(ctx)
	return context.WithValue(live, vmRunKey{}, vmRun{store, id, live, new(atomic.Pointer[liveResult])}), stop
}

// RunningStoppedVM verifies the database on every call, including after
// a lock wait or service restart. A cached Task or an old payload cannot
// substitute for a currently running task on the original mounted pool.
func (s *Service) RunningStoppedVM(ctx context.Context, t Task, raw string) (StoppedVM, error) {
	run, ok := ctx.Value(vmRunKey{}).(vmRun)
	if s == nil || ctx.Err() != nil || !ok || run.task != t.ID || run.live.Err() != nil {
		return StoppedVM{}, ErrVMTask
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.db != run.store || s.anchor == nil || !s.anchor.Mounted() {
		return StoppedVM{}, ErrVMTask
	}
	job, err := s.db.runningStoppedVM(ctx, t, raw)
	if err != nil || ctx.Err() != nil || run.live.Err() != nil || !s.anchor.Mounted() {
		return StoppedVM{}, ErrVMTask
	}
	return job, nil
}

func (s *Store) runningStoppedVM(ctx context.Context, t Task, raw string) (StoppedVM, error) {
	j, err := stoppedInput(raw)
	if err != nil || !inputServer.MatchString(t.ID) || t.State != "running" || t.Operation != MoveStoppedVM || t.Actor != j.actor() || t.RequestID != j.Order.Request {
		return StoppedVM{}, ErrVMTask
	}
	if !s.currentVM(ctx, t, raw) {
		return StoppedVM{}, ErrVMTask
	}
	return j, nil
}

func (s *Store) currentVM(ctx context.Context, t Task, raw string) bool {
	var current bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT 1 FROM tasks t JOIN inputs i ON t.id=i.task
  WHERE t.id=? AND t.actor=? AND t.request_id=? AND t.operation=?
    AND t.state='running' AND t.created=? AND i.payload=?)`,
		t.ID, t.Actor, t.RequestID, t.Operation, t.Created, raw).Scan(&current)
	return err == nil && current
}
