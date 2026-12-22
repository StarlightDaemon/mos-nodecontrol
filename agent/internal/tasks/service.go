package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Service dispatches task API calls through the agent's restricted Unix socket.
// A worker owns the store while the configured pool is available.
type Service struct {
	Notify     func(context.Context, string, string, string)
	CanExecute func() bool
	Execute    func(context.Context, Task, string, func(int, string) error) error
	// Audit, when set, is moved onto the pool while the task store is open.
	Audit   *audit.Log
	cfg     *config.Config
	refresh func(context.Context) (string, error)
	wake    chan struct{}
	mu      sync.RWMutex
	db      *Store
	anchor  *mos.PoolDir
}

func NewService(cfg *config.Config, refresh func(context.Context) (string, error)) *Service {
	return &Service{cfg: cfg, refresh: refresh, wake: make(chan struct{}, 1)}
}
func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *Service) Run(ctx context.Context) {
	pool := s.cfg.PoolMountPath()
	if pool == "" {
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		store, anchor, err := s.openPool()
		if err == nil {
			if store.recover() == nil {
				s.mu.Lock()
				s.db, s.anchor = store, anchor
				s.mu.Unlock()
				if s.Audit != nil {
					s.Audit.Attach(store)
				}
				s.work(ctx, store, anchor)
				if s.Audit != nil {
					s.Audit.Detach()
				}
				s.mu.Lock()
				s.db, s.anchor = nil, nil
				s.mu.Unlock()
			}
			store.Close()
			anchor.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(time.Minute, backoff*2)
	}
}

// Hold a directory descriptor across mount checks and all database access.
// If the mount changes during setup, never create a database on the underlay.
func (s *Service) openPool() (*Store, *mos.PoolDir, error) {
	anchor, err := mos.OpenPoolDir(s.cfg.MountInfoPath, s.cfg.PoolMountPath(), "tasks")
	if err != nil {
		return nil, nil, err
	}
	store, err := Open(anchor.Path())
	if err != nil {
		anchor.Close()
		return nil, nil, err
	}
	return store, anchor, nil
}
func (s *Service) work(ctx context.Context, store *Store, anchor *mos.PoolDir) {
	for ctx.Err() == nil && anchor.Mounted() {
		var id, operation string
		ready := s.CanExecute == nil || s.CanExecute()
		err := store.db.QueryRow("SELECT id,operation FROM tasks WHERE state='queued' AND (operation='inventory-refresh' OR ?) ORDER BY created LIMIT 1", ready).Scan(&id, &operation)
		if errors.Is(err, sql.ErrNoRows) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			case <-s.wake:
			}
			continue
		}
		if err != nil {
			return
		}
		// A query issued while unlocked can see a job that arrived after
		// the controls were locked. Keep it queued for the next unlock.
		if (operation == MoveStoppedVM || IsLiveVM(operation)) && s.CanExecute != nil && !s.CanExecute() {
			continue
		}
		if err := store.change(id, "queued", "running", 10, "worker started"); err != nil {
			if errors.Is(err, ErrConflict) {
				continue
			}
			return
		}
		detail := "operation completed"
		uncertain := operation == ReconcileLiveVM
		var result *liveResult
		if operation == "inventory-refresh" {
			detail, err = s.refresh(ctx)
		} else {
			var payload string
			var t Task
			err = store.db.QueryRow("SELECT payload FROM inputs WHERE task=?", id).Scan(&payload)
			if err == nil {
				t, err = scan(store.db.QueryRow("SELECT "+columns+" FROM tasks WHERE id=?", id))
			}
			if err == nil && operation != t.Operation {
				err = ErrConflict
			}
			if err == nil && s.Execute != nil {
				progress := func(percent int, detail string) error {
					if !anchor.Mounted() {
						return errors.New("task pool disconnected")
					}
					return store.change(id, "running", "running", percent, detail)
				}
				if IsLiveVM(operation) {
					worker, stop := vmContext(ctx, store, t.ID)
					if _, err = s.RunningLiveVM(worker, t, payload); err == nil {
						err = s.Execute(worker, t, payload, func(percent int, _ string) error {
							if _, err := s.RunningLiveVM(worker, t, payload); err != nil || percent < 0 || percent >= 100 {
								return ErrLiveVM
							}
							return progress(percent, "live VM task in progress")
						})
						recorded := worker.Value(vmRunKey{}).(vmRun).result.Load()
						uncertain = uncertain || err != ErrLiveVMNotStarted || recorded != nil
						if err == nil {
							if _, err = s.RunningLiveVM(worker, t, payload); err == nil && recorded != nil && recorded.task == t && recorded.input == payload {
								result = recorded
							} else {
								err = ErrLiveVM
							}
						}
					} else {
						err = ErrLiveVM
					}
					stop()
					if err != nil {
						err = ErrLiveVM
					}
				} else if operation == MoveStoppedVM {
					worker, stop := vmContext(ctx, store, t.ID)
					err = s.Execute(worker, t, payload, progress)
					stop()
					if err != nil {
						err = ErrVMTask
					}
				} else {
					err = s.Execute(ctx, t, payload, progress)
				}
			} else if err == nil {
				err = errors.New("operation unavailable")
			}
		}
		if ctx.Err() != nil {
			return
		}
		state := "succeeded"
		if result != nil && result.cancelled {
			state = "cancelled"
			detail = "live VM cancellation verified on this server"
		} else if err != nil {
			state = "failed"
			detail = err.Error()
			if uncertain {
				state = "interrupted"
				detail = "check live VM ownership before continuing"
			} else if IsLiveVM(operation) {
				detail = ErrLiveVM.Error()
			}
		}
		if !anchor.Mounted() || store.changeWithResult(id, "running", state, 100, detail, result) != nil {
			return
		}
		if s.Notify != nil && operation != "inventory-refresh" {
			s.Notify(ctx, id, operation, state)
		}
	}
}
func (s *Service) Register(m *http.ServeMux) {
	for _, pattern := range []string{"GET /tasks", "GET /tasks/{id}", "POST /tasks/inventory", "POST /tasks/{id}/cancel"} {
		m.Handle(pattern, s)
	}
}
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	db := s.db
	if db == nil || !s.anchor.Mounted() {
		s.signal()
		http.Error(w, "task pool unavailable", http.StatusServiceUnavailable)
		return
	}
	var err error
	var result any
	switch {
	case r.Method == "GET" && r.URL.Path == "/tasks":
		list, e := db.List()
		if e == nil {
			enrichTransfers(r.Context(), list)
		}
		result, err = list, e
	case r.Method == "GET":
		detail, e := db.Get(r.PathValue("id"))
		if e == nil {
			detail.Transfer = currentTransfer(r.Context(), detail.Task)
		}
		result, err = detail, e
	case r.Method == "POST" && r.URL.Path == "/tasks/inventory":
		result, err = db.Submit("local-console", r.Header.Get("Idempotency-Key"), "inventory-refresh")
		if err == nil {
			s.signal()
		}
	case r.Method == "POST":
		err = db.Cancel(r.PathValue("id"))
		result = map[string]bool{"cancelled": err == nil}
	default:
		http.Error(w, "unknown task operation", http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, sql.ErrNoRows) {
			code = http.StatusNotFound
		}
		if errors.Is(err, ErrConflict) {
			code = http.StatusConflict
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Service) Enqueue(actor, request, operation, payload string) (Task, error) {
	if IsLiveVM(operation) {
		return Task{}, ErrLiveVM
	}
	if operation == MoveStoppedVM {
		return Task{}, ErrVMTask
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || !s.anchor.Mounted() {
		return Task{}, errors.New("task pool unavailable")
	}
	t, err := s.db.submit(actor, request, operation, payload)
	if err == nil {
		s.signal()
	}
	return t, err
}

func (s *Service) CancelQueued(id, actor string) (Detail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || !s.anchor.Mounted() {
		return Detail{}, errors.New("task pool unavailable")
	}
	if err := s.db.change(id, "queued", "cancelled", 0, "cancelled by "+actor); err != nil {
		return Detail{}, err
	}
	return s.db.Get(id)
}
