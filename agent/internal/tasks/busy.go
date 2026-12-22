package tasks

import "errors"

// Busy includes unresolved live transfers awaiting an administrator.
func (s *Service) Busy() (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return false, errors.New("task pool unavailable")
	}
	var n int
	if err := s.db.db.QueryRow("SELECT COUNT(*) FROM tasks WHERE " + unfinishedTasks).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}
