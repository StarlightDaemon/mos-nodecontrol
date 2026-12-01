package migration

import "testing"

// Executable protocol model for one workload and one transfer. Persistent
// local facts are distinct from runtime flags and messages in flight. This
// checks ordering and retry semantics before implementing either MOS helper.
type model struct {
	sourceBooted, destBooted          bool
	sourceRuns, destRuns              bool
	sourceQuarantined, destPrepared   bool
	relinquished, accepted, committed bool
	message, acknowledgement          bool
}

func (s model) next() []model {
	var next []model
	change := func(f func(*model)) {
		n := s
		f(&n)
		if n != s {
			next = append(next, n)
		}
	}
	// Stop, then durably remove the source from discovery. All normal start
	// paths are modeled as using the same persisted source execution gate.
	if s.sourceBooted && s.sourceRuns {
		change(func(n *model) { n.sourceRuns = false })
	}
	if s.sourceBooted && !s.sourceRuns {
		change(func(n *model) { n.sourceQuarantined = true })
	}
	if s.sourceBooted && !s.sourceQuarantined && !s.relinquished {
		change(func(n *model) { n.sourceRuns = true })
	}
	if s.sourceQuarantined && s.destBooted {
		change(func(n *model) { n.destPrepared = true })
	}
	if s.sourceBooted && s.sourceQuarantined && s.destPrepared {
		change(func(n *model) { n.relinquished = true })
	}
	if s.relinquished && s.sourceBooted {
		change(func(n *model) { n.message = true })
	}
	if s.message && s.destBooted && s.destPrepared {
		change(func(n *model) { n.accepted = true; n.message = false })
	}
	if s.accepted && s.destBooted {
		change(func(n *model) { n.acknowledgement = true })
		change(func(n *model) { n.destRuns = true })
	}
	if s.acknowledgement && s.destRuns && s.sourceBooted {
		change(func(n *model) { n.committed = true })
	}
	// Lost delivery, duplicated delivery (resend), independent shutdowns and
	// boot autostart can interleave after every durable step.
	change(func(n *model) { n.message = false; n.acknowledgement = false })
	change(func(n *model) { n.sourceBooted = false; n.sourceRuns = false })
	change(func(n *model) { n.destBooted = false; n.destRuns = false })
	if !s.sourceBooted {
		change(func(n *model) { n.sourceBooted = true; n.sourceRuns = !n.sourceQuarantined && !n.relinquished })
	}
	if !s.destBooted {
		change(func(n *model) { n.destBooted = true; n.destRuns = n.accepted && n.destPrepared })
	}
	return next
}
func TestExclusiveExecutionModel(t *testing.T) {
	first := model{sourceBooted: true, destBooted: true, sourceRuns: true}
	seen := map[model]bool{first: true}
	queue := []model{first}
	committed := false
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if s.sourceRuns && s.destRuns || s.destRuns && !s.accepted || s.accepted && !s.relinquished || s.relinquished && !s.sourceQuarantined {
			t.Fatalf("unsafe reachable state %+v", s)
		}
		committed = committed || s.committed
		for _, n := range s.next() {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	if !committed {
		t.Fatal("no successful transfer reachable")
	}
	t.Logf("examined %d reachable states; committed destination reachable", len(seen))
}
