package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Service dispatches task API calls through the agent's restricted Unix socket.
// A worker owns the store while the configured pool is available.
type Service struct {
	cfg     *config.Config
	refresh func(context.Context) (string, error)
	wake    chan struct{}
	mu      sync.RWMutex
	db      *Store
	anchor  *os.File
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
				s.work(ctx, store, anchor)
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
func (s *Service) openPool() (*Store, *os.File, error) {
	pool := s.cfg.PoolMountPath()
	anchor, err := os.Open(pool)
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			anchor.Close()
		}
	}()
	if !mos.MatchesMount(s.cfg.MountInfoPath, pool, anchor) {
		return nil, nil, errors.New("task pool is unavailable")
	}
	held, err := anchor.Stat()
	if err != nil {
		return nil, nil, err
	}
	actual, err := os.Stat(pool)
	if err != nil || !os.SameFile(held, actual) {
		return nil, nil, errors.New("task pool changed")
	}
	dir := filepath.Join(fmt.Sprintf("/proc/self/fd/%d", anchor.Fd()), ".mos-nodecontrol", "tasks")
	parent := filepath.Dir(dir)
	if err := os.Mkdir(parent, 0700); err != nil && !os.IsExist(err) {
		return nil, nil, err
	}
	if st, err := os.Lstat(parent); err != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 {
		return nil, nil, errors.New("invalid pool state directory")
	}
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return nil, nil, err
	}
	store, err := Open(dir)
	if err != nil {
		return nil, nil, err
	}
	ok = true
	return store, anchor, nil
}
func (s *Service) work(ctx context.Context, store *Store, anchor *os.File) {
	for ctx.Err() == nil && mos.MatchesMount(s.cfg.MountInfoPath, s.cfg.PoolMountPath(), anchor) {
		var id string
		err := store.db.QueryRow("SELECT id FROM tasks WHERE state='queued' AND operation='inventory-refresh' ORDER BY created LIMIT 1").Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
			continue
		}
		if err != nil {
			return
		}
		if err := store.change(id, "queued", "running", 10, "collecting node inventory"); err != nil {
			if errors.Is(err, ErrConflict) {
				continue
			}
			return
		}
		detail, err := s.refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		state := "succeeded"
		if err != nil {
			state = "failed"
			detail = "inventory refresh failed"
		}
		if store.change(id, "running", state, 100, detail) != nil {
			return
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
	if db == nil || !mos.MatchesMount(s.cfg.MountInfoPath, s.cfg.PoolMountPath(), s.anchor) {
		s.signal()
		http.Error(w, "task pool unavailable", http.StatusServiceUnavailable)
		return
	}
	var err error
	var result any
	switch {
	case r.Method == "GET" && r.URL.Path == "/tasks":
		result, err = db.List()
	case r.Method == "GET":
		result, err = db.Get(r.PathValue("id"))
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
