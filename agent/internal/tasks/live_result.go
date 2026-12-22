package tasks

import (
	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// Never serialize this worker-local result. On process loss the new
// worker must obtain a new inspection of the original decision.
type liveResult struct {
	task      Task
	input     string
	cancelled bool
}

func (liveResult) String() string     { return "[local VM result]" }
func (r liveResult) GoString() string { return r.String() }

// RecordLiveResult is the only way for a live worker to report a terminal
// handover or cancellation. A nil executor error is insufficient. Check
// the active worker again after the independent native observation.
func (s *Service) RecordLiveResult(ctx context.Context, t Task, raw string, inspection vmguard.LiveInspection, observe func(context.Context, migration.LiveRecovery) error) error {
	j, err := s.RunningLiveVM(ctx, t, raw)
	if err != nil || !inspection.Matches(j.Task, j.Principal, j.Node, j.Revision, j.Proposal(), j.Plan) {
		return ErrLiveVM
	}
	cancelled, err := inspection.Outcome(ctx, observe)
	if err != nil {
		return ErrLiveVM
	}
	return s.recordLiveResult(ctx, t, raw, cancelled)
}

func (s *Service) recordLiveResult(ctx context.Context, t Task, raw string, cancelled bool) error {
	if _, err := s.RunningLiveVM(ctx, t, raw); err != nil {
		return ErrLiveVM
	}
	run := ctx.Value(vmRunKey{}).(vmRun)
	if run.result == nil || !run.result.CompareAndSwap(nil, &liveResult{t, raw, cancelled}) {
		return ErrLiveVM
	}
	return nil
}
