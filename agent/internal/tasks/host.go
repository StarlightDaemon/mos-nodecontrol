package tasks

import (
	"context"
	"database/sql"
	"errors"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
)

// The change record is private to local administration. The normal queue
// and its worker cannot claim or replay it. Keep safety stops and read-only
// tasks available while a change awaits inspection.
const pendingHost = "state NOT IN ('verified','cancelled','restored')"

func allowDuringHostChange(tx *sql.Tx, operation string) error {
	switch operation {
	case "stop", "inventory-refresh", "plan", "preview", "preview-evacuation":
		return nil
	}
	var pending bool
	if tx.QueryRow("SELECT EXISTS(SELECT 1 FROM host_changes WHERE "+pendingHost+")").Scan(&pending) != nil {
		return hostprep.ErrJournal
	}
	if pending {
		return hostprep.ErrBusy
	}
	return nil
}

func (s *Store) ReserveHost(ctx context.Context, r hostprep.Receipt, previous string) error {
	if !r.Valid() || r.State != hostprep.Reviewing {
		return hostprep.ErrJournal
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return hostprep.ErrJournal
	}
	defer tx.Rollback()
	now := utc()
	result, err := tx.ExecContext(ctx, `INSERT INTO host_changes(id,node,actor,operation,proof,target,required_mib,state,created,updated)
 SELECT ?,?,?,?,?,?,?,?,?,?
 WHERE NOT EXISTS(SELECT 1 FROM host_changes WHERE `+pendingHost+`)
 AND COALESCE((SELECT id FROM host_changes ORDER BY seq DESC LIMIT 1),'')=?
 AND NOT EXISTS(SELECT 1 FROM tasks WHERE state IN ('running','queued') AND operation<>'inventory-refresh')`,
		r.ID, r.Node, r.Actor, r.Operation, r.Proof, r.Target, r.RequiredMiB, r.State, now, now, previous)
	if err != nil {
		return hostprep.ErrJournal
	}
	n, err := result.RowsAffected()
	if err != nil {
		return hostprep.ErrJournal
	}
	if n != 1 {
		return hostprep.ErrBusy
	}
	// Bound the private history. Keep the newest 100 recorded decisions.
	_, err = tx.ExecContext(ctx, "DELETE FROM host_changes WHERE seq NOT IN (SELECT seq FROM host_changes ORDER BY seq DESC LIMIT 100) AND state IN ('verified','cancelled','restored')")
	if err != nil || tx.Commit() != nil {
		return hostprep.ErrJournal
	}
	return nil
}

func (s *Store) LatestHost(ctx context.Context) (hostprep.Receipt, error) {
	var r hostprep.Receipt
	err := s.db.QueryRowContext(ctx, "SELECT id,node,actor,operation,proof,target,required_mib,state FROM host_changes ORDER BY seq DESC LIMIT 1").Scan(
		&r.ID, &r.Node, &r.Actor, &r.Operation, &r.Proof, &r.Target, &r.RequiredMiB, &r.State)
	if errors.Is(err, sql.ErrNoRows) {
		return hostprep.Receipt{}, nil
	}
	if err != nil || !r.Valid() {
		return hostprep.Receipt{}, hostprep.ErrJournal
	}
	return r, nil
}

func (s *Store) AdvanceHost(ctx context.Context, r hostprep.Receipt, next hostprep.State) error {
	if !r.Allows(next) {
		return hostprep.ErrJournal
	}
	result, err := s.db.ExecContext(ctx, `UPDATE host_changes SET state=?,updated=?
 WHERE id=? AND node=? AND actor=? AND operation=? AND proof=? AND target=? AND required_mib=? AND state=?
 AND seq=(SELECT MAX(seq) FROM host_changes)`, next, utc(), r.ID, r.Node, r.Actor, r.Operation, r.Proof, r.Target, r.RequiredMiB, r.State)
	if err != nil {
		return hostprep.ErrJournal
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return hostprep.ErrJournal
	}
	return nil
}

func (s *Service) hostStore(f func(*Store) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return hostprep.ErrJournal
	}
	err := f(s.db)
	if !s.anchor.Mounted() {
		return hostprep.ErrJournal
	}
	return err
}

func (s *Service) ReserveHost(ctx context.Context, r hostprep.Receipt, previous string) error {
	return s.hostStore(func(db *Store) error { return db.ReserveHost(ctx, r, previous) })
}
func (s *Service) AdvanceHost(ctx context.Context, r hostprep.Receipt, next hostprep.State) error {
	return s.hostStore(func(db *Store) error { return db.AdvanceHost(ctx, r, next) })
}
func (s *Service) LatestHost(ctx context.Context) (hostprep.Receipt, error) {
	var r hostprep.Receipt
	err := s.hostStore(func(db *Store) error {
		var e error
		r, e = db.LatestHost(ctx)
		return e
	})
	if err != nil {
		return hostprep.Receipt{}, err
	}
	return r, nil
}
