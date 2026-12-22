// Package tasks journals asynchronous operations and their audit events.
package tasks

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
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
	// Workload (kind/name) and Destination (a server ID) come from the
	// task's own request when it names them, so a list can say which
	// workload a task is about and where it moves (OL-065). Empty otherwise.
	Workload    string `json:"workload,omitempty"`
	Destination string `json:"destination,omitempty"`
	// WorkloadID is the move record a task's request names by its ID (a
	// move, a check or a deletion of retained data name a workload only so).
	// The page matches it with the server's unfinished moves to mark a
	// failed move that needs Resume (D-092). Additive; empty otherwise.
	WorkloadID string `json:"workload_id,omitempty"`
	// A resume task has its own ID. This is the original interrupted move.
	Transaction string `json:"transaction,omitempty"`
	// Live source measurements are only attached to an authorized read.
	// They are never part of the journal or recovery decisions.
	Transfer *Transfer `json:"transfer,omitempty"`
	// Fresh is true only in the answer to the request that created the
	// task; a request sent again gets the same task with Fresh false. It
	// is not stored and not sent.
	Fresh bool `json:"-"`
}

var (
	inputName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	inputServer = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// named reads the workload, destination and workload ID a task's request
// names, each only when it has the expected shape.
func named(payload string) (workload, destination, workloadID, transaction string) {
	var input struct {
		Kind        string `json:"kind"`
		Name        string `json:"name"`
		Destination string `json:"destination"`
		Workload    string `json:"workload"`
		Transaction string `json:"transaction"`
		Operation   string `json:"operation"`
	}
	_ = json.Unmarshal([]byte(payload), &input)
	if IsLiveVM(input.Operation) {
		if job, err := liveVMInput(payload); err == nil {
			return "", job.Plan.Destination, job.Plan.Workload, job.Plan.Transaction
		}
		if job, err := decodeLiveVM(payload, true); err == nil {
			return "", job.Plan.Destination, job.Plan.Workload, job.Plan.Transaction
		}
		return "", "", "", ""
	}
	if input.Operation == MoveStoppedVM {
		if job, err := stoppedInput(payload); err == nil {
			g := job.Order.Offer.Grant
			return "", g.Destination, g.Workload, g.Transaction
		}
		return "", "", "", ""
	}
	if (input.Kind == "lxc" || input.Kind == "compose" || input.Kind == "docker") && inputName.MatchString(input.Name) {
		workload = input.Kind + "/" + input.Name
	}
	if inputServer.MatchString(input.Destination) {
		destination = input.Destination
	}
	if inputServer.MatchString(input.Workload) {
		workloadID = input.Workload
	}
	if input.Operation == "resume-move" && inputServer.MatchString(input.Transaction) {
		transaction = input.Transaction
	}
	return workload, destination, workloadID, transaction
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
type Store struct {
	db        *sql.DB
	dir       *os.File
	closeOnce sync.Once
	closeErr  error
	// Task changes write activity entries inside their own transaction,
	// outside the audit logger, so the store bounds them itself.
	pruneMu     sync.Mutex
	taskEntries int
	lastPrune   time.Time
}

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
CREATE TABLE IF NOT EXISTS audit (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT NOT NULL, kind TEXT NOT NULL,
 actor TEXT NOT NULL, subject TEXT NOT NULL, detail TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS host_changes (
 seq INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, node TEXT NOT NULL, actor TEXT NOT NULL,
 operation TEXT NOT NULL, proof TEXT NOT NULL, target TEXT NOT NULL, required_mib INTEGER NOT NULL,
 state TEXT NOT NULL, created TEXT NOT NULL, updated TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS one_host_change ON host_changes((1))
 WHERE state NOT IN ('verified','cancelled','restored');
PRAGMA user_version=2;
`
const columns = "id,request_id,actor,operation,state,progress,created,updated"

var ErrConflict = errors.New("task state or request conflicts with the existing record")

func utc() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") }

// Open requires an existing private directory on a verified pool. Caller owns
// the mount lifetime. All connections use the same SQLite settings.
func Open(dir string) (*Store, error) {
	root, err := privatefile.Pin(dir, true)
	if err != nil {
		return nil, err
	}
	main, err := databaseFiles(root, true)
	if err != nil {
		root.Close()
		return nil, err
	}
	// Refuse to recreate a database lost between inspection and SQLite open.
	dsn := url.URL{Scheme: "file", Path: fmt.Sprintf("/proc/self/fd/%d/%s", root.Fd(), databaseName), RawQuery: "mode=rw&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		root.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: root}
	if err := s.init(); err != nil {
		s.Close()
		return nil, err
	}
	if current, err := databaseFiles(root, false); err != nil || current == nil || !os.SameFile(main, current) {
		s.Close()
		return nil, privatefile.ErrUnsafe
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
func (s *Store) Close() error {
	s.closeOnce.Do(func() { s.closeErr = errors.Join(s.db.Close(), s.dir.Close()) })
	return s.closeErr
}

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
	var localID string
	state, detail := "queued", "request accepted"
	if IsLiveVM(operation) {
		job, err := decodeLiveVM(payload, true)
		if err != nil || operation != MoveLiveVM || job.actor() != actor || job.Request != request {
			return Task{}, ErrLiveVM
		}
		localID = job.Task
		state, detail = "confirming", "waiting for the local VM decision"
	}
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
		if old.Operation != operation ||
			localID != "" && old.ID != localID {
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
	if err := allowDuringHostChange(tx, operation); err != nil {
		return Task{}, err
	}
	now := utc()
	if localID == "" {
		localID = uuid.NewString()
	}
	t := Task{ID: localID, RequestID: request, Actor: actor, Operation: operation, State: state, Created: now, Updated: now}
	if _, err := tx.Exec("INSERT INTO tasks VALUES(?,?,?,?,?,?,?,?)", t.ID, request, actor, operation, t.State, 0, now, now); err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) VALUES(?,?,?,?)", t.ID, now, t.State, detail); err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec("INSERT INTO inputs VALUES(?,?)", t.ID, payload); err != nil {
		return Task{}, err
	}
	if err := auditTask(tx, t.ID, t.State, actor); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	s.boundTaskEntries()
	t.Fresh = true
	return t, nil
}

func (s *Store) change(id, from, to string, progress int, msg string) error {
	return s.changeWithResult(id, from, to, progress, msg, nil)
}

func (s *Store) changeWithResult(id, from, to string, progress int, msg string, result *liveResult) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := utc()
	// Match the inspected task and original payload in the same write as
	// its outcome. A generic queue cancellation cannot drop a recovery.
	var res sql.Result
	if result != nil {
		t := result.task
		if !IsLiveVM(t.Operation) || t.ID != id || from != "running" || t.State != from || progress != 100 ||
			(to != "cancelled" && to != "succeeded") || (to == "cancelled") != result.cancelled {
			return ErrConflict
		}
		res, err = tx.Exec(`UPDATE tasks SET state=?,progress=?,updated=?
 WHERE id=? AND state='running' AND actor=? AND request_id=? AND operation=? AND created=?
 AND EXISTS (SELECT 1 FROM inputs WHERE task=? AND payload=?)`,
			to, progress, now, id, t.Actor, t.RequestID, t.Operation, t.Created, id, result.input)
	} else {
		res, err = tx.Exec(`UPDATE tasks SET state=?,progress=?,updated=?,
 operation=CASE WHEN operation=? AND ?='interrupted' THEN ? ELSE operation END
 WHERE id=? AND state=? AND NOT (operation=? AND ?='cancelled')
 AND NOT (operation IN (?,?) AND (?='succeeded' OR (state='running' AND ?='cancelled')))`,
			to, progress, now, MoveLiveVM, to, ReconcileLiveVM, id, from, ReconcileLiveVM, to, MoveLiveVM, ReconcileLiveVM, to, to)
	}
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
	if from != to {
		if err := auditTask(tx, id, to, ""); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if from != to {
		s.boundTaskEntries()
	}
	return nil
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
	var payload string
	if err := tx.QueryRow("SELECT COALESCE((SELECT payload FROM inputs WHERE task=?),'')", id).Scan(&payload); err != nil {
		return Detail{}, err
	}
	t.Workload, t.Destination, t.WorkloadID, t.Transaction = named(payload)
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
	rows, err := s.db.Query("SELECT " + columns + ",COALESCE((SELECT payload FROM inputs WHERE task=tasks.id),'') FROM tasks ORDER BY created DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Task{}
	for rows.Next() {
		var t Task
		var payload string
		if err := rows.Scan(&t.ID, &t.RequestID, &t.Actor, &t.Operation, &t.State, &t.Progress, &t.Created, &t.Updated, &payload); err != nil {
			return nil, err
		}
		t.Workload, t.Destination, t.WorkloadID, t.Transaction = named(payload)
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
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) SELECT id,?,'queued','resuming durable migration after local unlock' FROM tasks WHERE state='running' AND operation IN ('move','evacuate','move-stopped-vm')", now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE tasks SET state='queued',updated=? WHERE state='running' AND operation IN ('move','evacuate','move-stopped-vm')", now); err != nil {
		return err
	}
	// Recovery never requeues a running live transfer as a new dispatch.
	if _, err := tx.Exec("INSERT INTO events(task,at,state,detail) SELECT id,?,'queued','reconcile live VM ownership after local unlock' FROM tasks WHERE state='running' AND operation IN (?,?)", now, MoveLiveVM, ReconcileLiveVM); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE tasks SET operation=?,state='queued',updated=? WHERE state='running' AND operation IN (?,?)", ReconcileLiveVM, now, MoveLiveVM, ReconcileLiveVM); err != nil {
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

// The activity record (package audit) shares the task database, so it is on
// the pool, survives restarts and is written in the same transaction as the
// task change it describes. The table is created beside the others; a
// version that does not know it ignores it.

// auditTask writes one activity entry for a task that entered state. Only
// the operation, the workload reference and the state are recorded, never
// the free-text detail of the task's own journal.
func auditTask(tx *sql.Tx, id, state, submitter string) error {
	var operation, payload string
	if err := tx.QueryRow("SELECT operation,COALESCE((SELECT payload FROM inputs WHERE task=tasks.id),'') FROM tasks WHERE id=?", id).Scan(&operation, &payload); err != nil {
		return err
	}
	if operation == "inventory-refresh" {
		return nil // housekeeping, not activity
	}
	// "<operation> [<kind>/<name> [<destination ID>]] <state>": the page
	// shows the destination by its name (OL-065).
	workload, destination, _, _ := named(payload)
	details := []string{}
	if workload != "" && destination != "" {
		details = append(details, operation+" "+workload+" "+destination+" "+state)
	}
	if workload != "" {
		details = append(details, operation+" "+workload+" "+state)
	}
	detail := operation + " " + state
	for _, d := range details {
		if c, ok := audit.Clean(audit.Entry{Kind: audit.Task, Actor: audit.Server, Detail: d}); ok && c.Detail != "" {
			detail = d
			break
		}
	}
	actor := audit.Server
	switch {
	case submitter == "local-console":
		actor = audit.Console
	case strings.HasPrefix(submitter, "peer:"), inputServer.MatchString(submitter):
		// A linked server submits under its node ID. Which server it was is
		// in the "command-received" entry beside this one (OL-084).
		actor = audit.Peer
	case submitter != "":
		actor = audit.Administrator
	}
	e, ok := audit.Clean(audit.Entry{Kind: audit.Task, Actor: actor, Subject: id, Detail: detail})
	if ok && e.Detail == "" {
		e.Detail = operation + " " + state // the workload name had unusual characters
		e, ok = audit.Clean(e)
	}
	if !ok {
		return nil
	}
	if _, err := tx.Exec("INSERT INTO audit(at,kind,actor,subject,detail) VALUES(?,?,?,?,?)", time.Now().UTC().Format(time.RFC3339), e.Kind, e.Actor, e.Subject, e.Detail); err != nil {
		return err
	}
	// The row limit is kept exactly; seq is the table's key, so this is cheap.
	_, err := tx.Exec("DELETE FROM audit WHERE seq<=(SELECT MAX(seq) FROM audit)-?", audit.MaxRows)
	return err
}

// boundTaskEntries applies the activity record's age limit (audit.MaxAge)
// after a task change: on the first change after opening, every 100 changes
// and at least once a day while tasks run, so a server whose activity is
// mostly tasks stays within it. The row limit is kept in auditTask.
func (s *Store) boundTaskEntries() {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	s.taskEntries++
	now := time.Now()
	if s.taskEntries%100 != 0 && now.Sub(s.lastPrune) < 24*time.Hour {
		return
	}
	if s.PruneAudit(now.Add(-audit.MaxAge), audit.MaxRows) == nil {
		s.lastPrune = now
	}
}

// AppendAudit implements audit.Backend.
func (s *Store) AppendAudit(e audit.Entry) error {
	_, err := s.db.Exec("INSERT INTO audit(at,kind,actor,subject,detail) VALUES(?,?,?,?,?)", e.Time, e.Kind, e.Actor, e.Subject, e.Detail)
	return err
}

func (s *Store) auditRows(query string, args ...any) ([]audit.Entry, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []audit.Entry{}
	for rows.Next() {
		var e audit.Entry
		if err := rows.Scan(&e.Seq, &e.Time, &e.Kind, &e.Actor, &e.Subject, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AuditSince implements audit.Backend.
func (s *Store) AuditSince(seq uint64, limit int) ([]audit.Entry, error) {
	return s.auditRows("SELECT seq,at,kind,actor,subject,detail FROM audit WHERE seq>? ORDER BY seq LIMIT ?", seq, limit)
}

// AuditTail implements audit.Backend.
func (s *Store) AuditTail(limit int) ([]audit.Entry, error) {
	return s.auditRows("SELECT seq,at,kind,actor,subject,detail FROM (SELECT * FROM audit ORDER BY seq DESC LIMIT ?) ORDER BY seq", limit)
}

// PruneAudit implements audit.Backend: entries older than before go, and
// all but the newest keep.
func (s *Store) PruneAudit(before time.Time, keep int) error {
	_, err := s.db.Exec("DELETE FROM audit WHERE at<? OR seq<=(SELECT COALESCE(MAX(seq),0) FROM audit)-?", before.UTC().Format(time.RFC3339), keep)
	return err
}
