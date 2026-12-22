package tasks

import (
	"context"
	"database/sql"
	"errors"
)

// HoldLiveVM must commit before publishing a decision in the protected
// VM directory. This state is deliberately invisible to the worker.
func (s *Service) HoldLiveVM(ctx context.Context, j LiveVM) (Task, error) {
	raw, err := j.encoded(true)
	if err != nil || s == nil || ctx.Err() != nil || s.CanExecute != nil && !s.CanExecute() {
		return Task{}, ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return Task{}, ErrLiveVM
	}
	t, err := s.db.submit(j.actor(), j.Request, MoveLiveVM, raw)
	if errors.Is(err, ErrConflict) {
		return Task{}, ErrConflict
	}
	if err != nil || t.State != "confirming" || t.Operation != MoveLiveVM || t.ID != j.Task || !s.anchor.Mounted() || ctx.Err() != nil {
		return Task{}, ErrLiveVM
	}
	return t, nil
}

// AbandonLiveVM can only retire a reservation that has never been
// activated. Retain the request and task IDs to prevent a delayed or
// repeated submission from reviving it. This cannot cancel a move.
// A local administrator can close a reservation after the dashboard's
// grant is gone. Never permit that exception on activation.
func (s *Service) AbandonLiveVM(ctx context.Context, j LiveVM, updated string) error {
	if s == nil || ctx.Err() != nil || updated == "" || j.Revision != ([32]byte{}) || s.CanExecute != nil && !s.CanExecute() {
		return ErrLiveVM
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return ErrLiveVM
	}
	_, err := s.db.settleHold(ctx, j, "", updated)
	if err != nil || !s.anchor.Mounted() || ctx.Err() != nil {
		return ErrLiveVM
	}
	return nil
}

func (s *Store) activateLiveVM(ctx context.Context, j LiveVM, raw string) (Task, error) {
	if raw == "" || j.Revision == ([32]byte{}) {
		return Task{}, ErrLiveVM
	}
	return s.settleHold(ctx, j, raw, "")
}

// Publish the revision and make the task runnable in one transaction.
// The only alternative is an explicit, version-matched abandonment.
func (s *Store) settleHold(ctx context.Context, j LiveVM, raw, updated string) (Task, error) {
	activate := raw != ""
	if activate {
		if value, err := j.payload(); err != nil || value != raw || updated != "" {
			return Task{}, ErrLiveVM
		}
	} else if updated == "" || j.Revision != ([32]byte{}) {
		return Task{}, ErrLiveVM
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, ErrLiveVM
	}
	defer tx.Rollback()
	t, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM tasks WHERE actor=? AND request_id=?", j.actor(), j.Request))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrConflict
	}
	if err != nil {
		return Task{}, ErrLiveVM
	}
	if t.ID != j.Task || !IsLiveVM(t.Operation) {
		return Task{}, ErrConflict
	}
	var saved string
	if tx.QueryRowContext(ctx, "SELECT payload FROM inputs WHERE task=?", t.ID).Scan(&saved) != nil {
		return Task{}, ErrLiveVM
	}
	if t.State != "confirming" {
		if activate && saved == raw {
			return t, nil
		}
		return Task{}, ErrConflict
	}
	held, err := decodeLiveVM(saved, true)
	match := j
	match.Revision = [32]byte{}
	if !activate && match.AccessReview == "" {
		match.AccessReview = held.AccessReview
	}
	if err != nil || held != match || t.Operation != MoveLiveVM || t.Progress != 0 || updated != "" && updated != t.Updated {
		return Task{}, ErrConflict
	}
	state, detail := "cancelled", "local administrator closed a pending VM decision"
	if activate {
		if allowDuringHostChange(tx, MoveLiveVM) != nil {
			return Task{}, ErrLiveVM
		}
		change, err := tx.ExecContext(ctx, "UPDATE inputs SET payload=? WHERE task=? AND payload=?", raw, t.ID, saved)
		if err != nil {
			return Task{}, ErrLiveVM
		}
		if n, err := change.RowsAffected(); err != nil || n != 1 {
			return Task{}, ErrConflict
		}
		state, detail = "queued", "local VM approval recorded"
	}
	now := utc()
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,updated=? WHERE id=? AND operation=? AND state='confirming' AND updated=?`, state, now, t.ID, MoveLiveVM, t.Updated)
	if err != nil {
		return Task{}, ErrLiveVM
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return Task{}, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(task,at,state,detail) VALUES(?,?,?,?)", t.ID, now, state, detail); err != nil || auditTask(tx, t.ID, state, j.actor()) != nil || ctx.Err() != nil || tx.Commit() != nil {
		return Task{}, ErrLiveVM
	}
	s.boundTaskEntries()
	t.Fresh, t.Updated, t.State = true, now, state
	return t, nil
}
