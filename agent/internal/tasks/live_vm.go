package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

const (
	MoveLiveVM      = "move-live-vm"
	ReconcileLiveVM = "reconcile-live-vm"
)

var ErrLiveVM = errors.New("could not verify the live VM task on this server")

// Only a first worker that positively knows it never attempted a transfer
// may return this exact error. Every other worker error leaves ownership
// unresolved until an administrator requests reconciliation.
var ErrLiveVMNotStarted = errors.New("the live VM worker did not begin this move")

const unfinishedTasks = "(state IN ('queued','running','confirming') OR (state='interrupted' AND operation='" + ReconcileLiveVM + "'))"

func IsLiveVM(op string) bool { return op == MoveLiveVM || op == ReconcileLiveVM }

// LiveVM uses a local task ID allocated before confirmation. The order
// measurements remain in the private VM directory. No name, disk path,
// guest document, native command or reusable login belongs in this input.
type LiveVM struct {
	Task, Node, Principal, AccessReview string             `json:"-"`
	Request, Initiator                  string             `json:"-"`
	Plan                                migration.LivePlan `json:"-"`
	Revision                            [32]byte           `json:"-"`
}

func (LiveVM) String() string     { return "[private live VM job]" }
func (j LiveVM) GoString() string { return j.String() }

type liveInput struct {
	Version                                                 int
	Operation                                               string `json:"operation"`
	Task, Node, Principal, AccessReview, Request, Initiator string
	Plan                                                    migration.LivePlan
	Revision                                                [32]byte
}

func (liveInput) String() string     { return "[private live VM input]" }
func (j liveInput) GoString() string { return j.String() }

func (j LiveVM) actor() string {
	if j.Initiator == j.Node {
		return "local-administrator"
	}
	return j.Initiator
}

func (j LiveVM) Proposal() migration.LiveProposal {
	p := j.Plan
	p.Review = [32]byte{}
	return migration.LiveProposal{Request: j.Request, Initiator: j.Initiator, Intent: p}
}

func (j LiveVM) payload() (string, error) {
	return j.encoded(false)
}

// A reservation has no revision and is never valid worker input.
func (j LiveVM) encoded(held bool) (string, error) {
	if _, err := j.Proposal().Digest(); err != nil || j.Plan.Review == ([32]byte{}) || (j.Revision == ([32]byte{})) != held ||
		!inputServer.MatchString(j.Task) || j.Task == uuid.Nil.String() || j.Task == j.Request ||
		j.Node != j.Plan.Source && j.Node != j.Plan.Destination || !hashID(j.Principal) ||
		j.Initiator == j.Node && j.AccessReview != "" || j.Initiator != j.Node && !hashID(j.AccessReview) {
		return "", ErrLiveVM
	}
	raw, err := json.Marshal(liveInput{1, MoveLiveVM, j.Task, j.Node, j.Principal, j.AccessReview, j.Request, j.Initiator, j.Plan, j.Revision})
	if err != nil || len(raw) > 4096 {
		return "", ErrLiveVM
	}
	return string(raw), nil
}

func liveVMInput(raw string) (LiveVM, error) {
	return decodeLiveVM(raw, false)
}

func decodeLiveVM(raw string, held bool) (LiveVM, error) {
	var v liveInput
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &v) != nil {
		return LiveVM{}, ErrLiveVM
	}
	j := LiveVM{v.Task, v.Node, v.Principal, v.AccessReview, v.Request, v.Initiator, v.Plan, v.Revision}
	expected, err := j.encoded(held)
	if err != nil || expected != raw {
		return LiveVM{}, ErrLiveVM
	}
	return j, nil
}

func (s *Service) EnqueueLiveVM(ctx context.Context, j LiveVM) (Task, error) {
	raw, err := j.payload()
	if err != nil || s == nil || ctx.Err() != nil || s.CanExecute != nil && !s.CanExecute() {
		return Task{}, ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return Task{}, ErrLiveVM
	}
	t, err := s.db.activateLiveVM(ctx, j, raw)
	if errors.Is(err, ErrConflict) {
		return Task{}, ErrConflict
	}
	if err != nil || !s.anchor.Mounted() || ctx.Err() != nil {
		return Task{}, ErrLiveVM
	}
	s.signal()
	return t, nil
}

// FindLiveVM resolves a lost submission response. The caller may lack the
// preallocated task ID and must omit the private approval revision. Only
// matching public task status is returned, never the saved decision.
func (s *Service) FindLiveVM(ctx context.Context, j LiveVM) (Task, bool, error) {
	if s == nil || ctx.Err() != nil || j.Revision != ([32]byte{}) {
		return Task{}, false, ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return Task{}, false, ErrLiveVM
	}
	var t Task
	var raw string
	err := s.db.db.QueryRowContext(ctx, `SELECT t.id,t.request_id,t.actor,t.operation,t.state,
		t.progress,t.created,t.updated,i.payload FROM tasks t LEFT JOIN inputs i ON i.task=t.id
		WHERE t.actor=? AND t.request_id=?`, j.actor(), j.Request).Scan(&t.ID, &t.RequestID, &t.Actor, &t.Operation, &t.State, &t.Progress, &t.Created, &t.Updated, &raw)
	if !s.anchor.Mounted() || ctx.Err() != nil {
		return Task{}, false, ErrLiveVM
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, ErrLiveVM
	}
	prev, err := decodeLiveVM(raw, t.State == "confirming")
	if err != nil && t.State == "cancelled" && t.Operation == MoveLiveVM {
		prev, err = decodeLiveVM(raw, true)
	}
	if j.Task == "" {
		j.Task = t.ID
	}
	prev.Revision = [32]byte{}
	if err != nil || !IsLiveVM(t.Operation) || t.State == "confirming" && t.Operation != MoveLiveVM || t.ID != j.Task || prev != j {
		return Task{}, false, ErrConflict
	}
	return t, true, nil
}

// RunningLiveVM must be called again at each authority check. A worker
// from before a restart cannot resume using a cached task or old context.
func (s *Service) RunningLiveVM(ctx context.Context, t Task, raw string) (LiveVM, error) {
	run, ok := ctx.Value(vmRunKey{}).(vmRun)
	if s == nil || ctx.Err() != nil || !ok || run.task != t.ID || run.live.Err() != nil ||
		s.CanExecute != nil && !s.CanExecute() {
		return LiveVM{}, ErrLiveVM
	}
	j, err := liveVMInput(raw)
	if err != nil || t.ID != j.Task || t.Actor != j.actor() || t.RequestID != j.Request || !IsLiveVM(t.Operation) || t.State != "running" {
		return LiveVM{}, ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.db != run.store || s.anchor == nil || !s.anchor.Mounted() {
		return LiveVM{}, ErrLiveVM
	}
	if !s.db.currentVM(ctx, t, raw) || ctx.Err() != nil || run.live.Err() != nil || !s.anchor.Mounted() {
		return LiveVM{}, ErrLiveVM
	}
	return j, nil
}

// RetryLiveVM queues an inspection of one exact interrupted task. The
// caller reviews the current status first and never needs the stored
// decision. A second confirmation cannot start another inspection.
func (s *Service) RetryLiveVM(ctx context.Context, j LiveVM, updated string) error {
	if j.Task == "" || updated == "" || j.Revision != ([32]byte{}) || s == nil ||
		ctx.Err() != nil || s.CanExecute != nil && !s.CanExecute() {
		return ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return ErrLiveVM
	}
	tx, err := s.db.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrLiveVM
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT i.payload FROM tasks t JOIN inputs i ON t.id=i.task
 WHERE t.id=? AND t.actor=? AND t.request_id=? AND t.operation=? AND t.updated=? AND t.state='interrupted'`,
		j.Task, j.actor(), j.Request, ReconcileLiveVM, updated).Scan(&raw)
	if err != nil {
		return ErrLiveVM
	}
	prev, err := liveVMInput(raw)
	prev.Revision = [32]byte{}
	if err != nil || prev != j || allowDuringHostChange(tx, ReconcileLiveVM) != nil {
		return ErrLiveVM
	}
	now := utc()
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET state='queued',progress=0,updated=?
 WHERE id=? AND operation=? AND updated=? AND state='interrupted'`, now, j.Task, ReconcileLiveVM, updated)
	if err != nil {
		return ErrLiveVM
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrLiveVM
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO events(task,at,state,detail) VALUES(?,?,'queued',?)",
		j.Task, now, "check live VM ownership after administrator review"); err != nil ||
		auditTask(tx, j.Task, "queued", j.actor()) != nil || ctx.Err() != nil || !s.anchor.Mounted() ||
		tx.Commit() != nil || !s.anchor.Mounted() {
		return ErrLiveVM
	}
	s.db.boundTaskEntries()
	s.signal()
	return nil
}
