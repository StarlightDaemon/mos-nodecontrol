package tasks

import (
	"context"
	"encoding/json"
	"errors"
)

// LinkTask is the part of an unfinished task relevant to removal.
// Never include the raw request, administrator, event text or host paths.
type LinkTask struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Move     bool   `json:"move"`
	Workload string `json:"workload,omitempty"`
	Profile  string `json:"profile,omitempty"`
}

var errLinkTasks = errors.New("could not check active tasks for this link")

func (s *Service) LinkTasks(ctx context.Context, peer string) ([]LinkTask, error) {
	if s == nil || !inputServer.MatchString(peer) {
		return nil, errLinkTasks
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.anchor == nil || !s.anchor.Mounted() {
		return nil, errLinkTasks
	}
	linked, err := s.db.linkTasks(ctx, peer)
	if err != nil || !s.anchor.Mounted() {
		return nil, errLinkTasks
	}
	return linked, nil
}

// Query active work directly, including older tasks outside the history
// page. Bound both the work and the result. Excess means incomplete.
func (s *Store) linkTasks(ctx context.Context, peer string) ([]LinkTask, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,t.state,t.actor,t.request_id,t.operation,COALESCE(i.payload,'')
FROM tasks t LEFT JOIN inputs i ON i.task=t.id
WHERE `+unfinishedTasks+` AND t.operation!='inventory-refresh'
ORDER BY t.created,t.id LIMIT 257`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var linked []LinkTask
	for n := 0; rows.Next(); n++ {
		var t LinkTask
		var actor, request, op, payload string
		if n >= 256 || rows.Scan(&t.ID, &t.State, &actor, &request, &op, &payload) != nil ||
			!inputServer.MatchString(t.ID) || len(payload) > 256<<10 || !json.Valid([]byte(payload)) {
			return nil, errLinkTasks
		}
		workload, destination, profile, _ := named(payload)
		linkedSource := false
		if IsLiveVM(op) {
			job, err := decodeLiveVM(payload, t.State == "confirming")
			if err != nil || t.State == "confirming" && op != MoveLiveVM || job.Task != t.ID || job.Request != request || actor != job.actor() {
				return nil, errLinkTasks
			}
			linkedSource = job.Plan.Source == peer
		}
		if op == MoveStoppedVM {
			job, err := stoppedInput(payload)
			if err != nil || actor != job.actor() || job.Order.Request != request {
				return nil, errLinkTasks
			}
			linkedSource = job.Order.Offer.Grant.Source == peer
		}
		if actor != peer && destination != peer && !linkedSource {
			continue
		}
		t.Workload, t.Profile = workload, profile
		switch op {
		case "move", "auto-move", "resume-move", "evacuate", MoveStoppedVM, MoveLiveVM, ReconcileLiveVM:
			t.Move = true
		}
		linked = append(linked, t)
	}
	return linked, rows.Err()
}
