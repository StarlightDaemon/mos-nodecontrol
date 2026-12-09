package tasks

import "errors"

// Busy says whether a task is queued or running (D-069: remote maintenance
// waits for every task to finish).
func (s *Service) Busy() (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return false, errors.New("task pool unavailable")
	}
	var n int
	if err := s.db.db.QueryRow("SELECT COUNT(*) FROM tasks WHERE state IN ('queued','running')").Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}
