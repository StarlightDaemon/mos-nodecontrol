// Package tasks journals asynchronous operations and their audit events.
package tasks

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type Task struct {
	ID        string `json:"id"`
	RequestID string `json:"request_id"`
	Actor     string `json:"actor"`
	Operation string `json:"operation"`
	State     string `json:"state"`
	Progress  int    `json:"progress"`
	Created   string `json:"created_at"`
	Updated   string `json:"updated_at"`
}
type Event struct {
	Time   string `json:"time"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}
type Detail struct {
	Task
	Events []Event `json:"events"`
}
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS tasks (
 id TEXT PRIMARY KEY, request_id TEXT NOT NULL, actor TEXT NOT NULL,
 operation TEXT NOT NULL, state TEXT NOT NULL, progress INTEGER NOT NULL,
 created TEXT NOT NULL, updated TEXT NOT NULL, UNIQUE(actor,request_id)
);
CREATE TABLE IF NOT EXISTS events (
 seq INTEGER PRIMARY KEY, task TEXT NOT NULL REFERENCES tasks(id),
 at TEXT NOT NULL, state TEXT NOT NULL, detail TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_by_task ON events(task,seq);
CREATE INDEX IF NOT EXISTS tasks_by_state ON tasks(state,created);
CREATE TABLE IF NOT EXISTS inputs(task TEXT PRIMARY KEY REFERENCES tasks(id), payload TEXT NOT NULL);
PRAGMA user_version=2;
`
const columns = "id,request_id,actor,operation,state,progress,created,updated"

var ErrConflict = errors.New("task state or request conflicts with the existing record")

func utc() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") }

// Open requires an existing private directory on a verified pool. Caller owns
// the mount lifetime. All connections use the same SQLite settings.
func Open(dir string) (*Store, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("task storage requires a private directory")
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "tasks.db"), RawQuery: "_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db}
	if err := s.init(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) init() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 2 {
		return fmt.Errorf("unsupported task schema %d", version)
	}
	var journal string
	if err := s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return err
	}
	if journal != "wal" {
		return errors.New("task database requires WAL")
	}
	if _, err := s.db.Exec("PRAGMA synchronous=FULL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Close() error { return s.db.Close() }

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.RequestID, &t.Actor, &t.Operation, &t.State, &t.Progress, &t.Created, &t.Updated)
	return t, err
}

func (s *Store) Submit(actor, request, operation string) (Task, error) {
	if operation != "inventory-refresh" {
		return Task{}, errors.New("unsupported task")
	}
	return s.submit(actor, request, operation, "")
}
func (s *Store) submit(actor, request, operation, payload string) (Task, error) {
	requestID, err := uuid.Parse(request)
	if err != nil || requestID == uuid.Nil {
		return Task{}, errors.New("expected a request UUID")
	}
	request = requestID.String()
	if actor == "" {
		return Task{}, errors.New("unsupported task")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	old, err := scan(tx.QueryRow("SELECT "+columns+" FROM tasks WHERE actor=? AND request_id=?", actor, request))
	if err == nil {
		if old.Operation != operation {
			return Task{}, ErrConflict
		}
		var stored string
		if err := tx.QueryRow("SELECT COALESCE((SELECT payload FROM inputs WHERE task=?),'')", old.ID).Scan(&stored); err != nil {
			return Task{}, err
		}
		if stored != payload {
			return Task{}, ErrConflict
		}
		return old, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Task{}, err
	}
	now := utc()
	t := Task{uuid.NewString(), request, actor, operation, "queued", 0, now, now}
	if _, err := tx.Exec("INSERT INTO tasks VALUES(?,?,?,?,?,?,?,?)", t.ID, request, actor, operation, t.State, 0, now, now); err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) VALUES(?,?,?,?)", t.ID, now, t.State, "request accepted"); err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec("INSERT INTO inputs VALUES(?,?)", t.ID, payload); err != nil {
		return Task{}, err
	}
	return t, tx.Commit()
}

func (s *Store) change(id, from, to string, progress int, msg string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := utc()
	res, err := tx.Exec("UPDATE tasks SET state=?,progress=?,updated=? WHERE id=? AND state=?", to, progress, now, id, from)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) VALUES(?,?,?,?)", id, now, to, msg); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Cancel(id string) error {
	return s.change(id, "queued", "cancelled", 0, "cancelled by local administrator")
}

func (s *Store) Get(id string) (Detail, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	t, err := scan(tx.QueryRow("SELECT "+columns+" FROM tasks WHERE id=?", id))
	if err != nil {
		return Detail{}, err
	}
	rows, err := tx.Query("SELECT at,state,detail FROM events WHERE task=? ORDER BY seq", id)
	if err != nil {
		return Detail{}, err
	}
	defer rows.Close()
	d := Detail{Task: t, Events: []Event{}}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Time, &e.State, &e.Detail); err != nil {
			return Detail{}, err
		}
		d.Events = append(d.Events, e)
	}
	return d, rows.Err()
}
func (s *Store) List() ([]Task, error) {
	rows, err := s.db.Query("SELECT " + columns + " FROM tasks ORDER BY created DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Task{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// Inventory reads and epoch-bound migration jobs can resume. A lifecycle
// action with an unknown result needs operator reconciliation.
func (s *Store) recover() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := utc()
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) SELECT id,?,'queued','resuming interrupted inventory read' FROM tasks WHERE state='running' AND operation='inventory-refresh'", now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE tasks SET state='queued',progress=0,updated=? WHERE state='running' AND operation='inventory-refresh'", now); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) SELECT id,?,'queued','resuming durable migration after local unlock' FROM tasks WHERE state='running' AND operation IN ('move','evacuate')", now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE tasks SET state='queued',updated=? WHERE state='running' AND operation IN ('move','evacuate')", now); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) SELECT id,?,'interrupted','inspect actual workload and transaction state before retry' FROM tasks WHERE state='running'", now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE tasks SET state='interrupted',updated=? WHERE state='running'", now); err != nil {
		return err
	}
	return tx.Commit()
}
