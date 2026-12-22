package control

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// Destination suggestions (F-10, D-068): advice shown in the plan. The
// administrator still picks; nothing moves by itself.

// Ranked is one linked server that passes every check, with what it keeps
// free after the move.
type Ranked struct {
	Node           string `json:"node"`
	MemoryAfterMiB int64  `json:"memory_after_mib"`
	SpaceAfterMiB  int64  `json:"space_after_mib"`
}

// LeftOut is a linked server that would not take this move, and why.
type LeftOut struct {
	Node string `json:"node"`
	Why  string `json:"why"`
}

// DestinationPick says which linked server the plan would pick, and why.
type DestinationPick struct {
	Pick   string    `json:"pick"`
	Why    string    `json:"why"`
	Ranked []Ranked  `json:"ranked"`
	Left   []LeftOut `json:"left"`
}

// suggest asks every linked server the same signed plan question as the
// chosen destination (the chosen one's answer is reused), and ranks those
// that pass every check by free memory after the move, then free pool space
// after the move.
func (s *Service) suggest(ctx context.Context, q Command, ask planAsk, p MovePlan, chosen planFacts) *DestinationPick {
	if p.MemoryMiB == nil || p.ArchiveMiB == nil || p.ExpandedMiB == nil {
		return nil
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return nil
	}
	type result struct {
		id  string
		f   planFacts
		err error
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	results := []result{{id: q.Destination, f: chosen}}
	for _, peer := range peers {
		if peer.NodeID == q.Destination || peer.NodeID == s.NodeID() {
			continue
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			var f planFacts
			err := s.rpc(ctx, id, "plan-facts", ask, &f)
			mu.Lock()
			results = append(results, result{id, f, err})
			mu.Unlock()
		}(peer.NodeID)
	}
	wg.Wait()
	rules, err := s.rules()
	if err != nil {
		return nil
	}
	rule, hasRule := rules[q.Kind+"/"+q.Name]
	out := &DestinationPick{Ranked: []Ranked{}, Left: []LeftOut{}}
	for _, r := range results {
		if r.err != nil {
			why := "could not be asked"
			if errors.Is(r.err, errOldPlanner) {
				why = "runs an older MOS NodeControl that cannot plan moves"
			} else if reason := askFailure(r.err); reason != "" {
				why += " (" + reason + ")"
			}
			out.Left = append(out.Left, LeftOut{r.id, why})
			continue
		}
		pp := p
		pp.Destination = r.id
		if err := networkAnswer(ask, r.f); err != nil {
			out.Left = append(out.Left, LeftOut{r.id, err.Error()})
			continue
		}
		why := ""
		for _, c := range planChecks(r.f.Reasons, r.f, pp) {
			if !c.OK {
				why = "fails: " + c.What
				break
			}
		}
		if why == "" && hasRule {
			var tags []string
			if r.f.Tags != nil {
				tags = cleanReceived(r.f.Tags)
			}
			if u := unmet(rule, tags); u != "" {
				why = "placement rule not met: " + u
			}
		}
		for _, port := range r.f.PortsInUse {
			if why == "" && slices.Contains(p.portsWanted, port) {
				why = "published port " + port + " is in use there"
			}
		}
		if why != "" {
			out.Left = append(out.Left, LeftOut{r.id, why})
			continue
		}
		out.Ranked = append(out.Ranked, Ranked{r.id, int64(r.f.Memory>>20) - int64(*p.MemoryMiB), int64(r.f.Space>>20) - int64(*p.ArchiveMiB+*p.ExpandedMiB)})
	}
	slices.SortFunc(out.Ranked, func(a, b Ranked) int {
		return cmp.Or(cmp.Compare(b.MemoryAfterMiB, a.MemoryAfterMiB), cmp.Compare(b.SpaceAfterMiB, a.SpaceAfterMiB), cmp.Compare(a.Node, b.Node))
	})
	slices.SortFunc(out.Left, func(a, b LeftOut) int { return cmp.Compare(a.Node, b.Node) })
	// A refusing tie binds the workload to this server whatever the
	// destination: the ranked servers pass the destination checks, but the
	// plan itself is refused, so the advice must not read as a go-ahead.
	refused := slices.ContainsFunc(p.Ties, func(t Tie) bool { return t.Refused })
	every, only := "pass every check", "passes every check"
	if refused {
		every, only = "pass every destination check", "passes every destination check"
	}
	switch {
	case len(out.Ranked) == 0:
		out.Why = "no linked server passes every check for this move"
	case len(out.Ranked) == 1:
		out.Pick = out.Ranked[0].Node
		out.Why = fmt.Sprintf("the only linked server that %s; it keeps %d MiB of memory and %d MiB of pool space free after the move", only, out.Ranked[0].MemoryAfterMiB, out.Ranked[0].SpaceAfterMiB)
	default:
		a, b := out.Ranked[0], out.Ranked[1]
		out.Pick = a.Node
		if a.MemoryAfterMiB == b.MemoryAfterMiB {
			out.Why = fmt.Sprintf("of %d servers that %s, it keeps as much memory free after the move as the next (%d MiB) and the most pool space (%d MiB)", len(out.Ranked), every, a.MemoryAfterMiB, a.SpaceAfterMiB)
		} else {
			out.Why = fmt.Sprintf("of %d servers that %s, it keeps the most memory free after the move (%d MiB; then %d MiB of pool space)", len(out.Ranked), every, a.MemoryAfterMiB, a.SpaceAfterMiB)
		}
	}
	if refused && out.Pick != "" {
		out.Why += ". It would be suitable once the refused item above is fixed"
	}
	return out
}

// askFailure is the reason a server gave for not answering the plan
// question, in the page's words where one is known, and short.
func askFailure(err error) string {
	if errors.As(err, new(peerLocked)) {
		return "workload controls are locked on that server"
	}
	reason := strings.TrimSpace(strings.TrimPrefix(err.Error(), "peer refused: "))
	if reason == "" {
		return ""
	}
	if r := []rune(reason); len(r) > 160 {
		reason = string(r[:159]) + "…"
	}
	return reason
}
