package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// Placement tags and rules (F-09, D-067). A server's tags say what it has
// ("ssd", "gpu", "ups"); a workload's rules say which tags its destination
// needs and which it must avoid. A rule only refuses or warns: it never
// starts, stops or moves anything, never widens what a move profile allows,
// and does not touch fences, epochs or the start gate.

const (
	TagsFile  = "tags.json"
	RulesFile = "workload-rules.json"
	MaxTags   = 16
	maxRules  = 256
)

var tagPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)

// Rule is one workload's placement rule.
type Rule struct {
	Needs []string `json:"needs"`
	Avoid []string `json:"avoid"`
}

type tagsFile struct {
	Version int      `json:"version"`
	Tags    []string `json:"tags"`
}

type rulesFile struct {
	Version int             `json:"version"`
	Rules   map[string]Rule `json:"rules"`
}

var tagsMu sync.Mutex

// CleanTags checks a list of tags: each matches the pattern, no repeats, at
// most MaxTags; sorted.
func CleanTags(in []string) ([]string, error) {
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !tagPattern.MatchString(t) {
			return nil, errors.New("invalid placement tag. Use lower-case letters, digits and hyphens, at most 24 characters")
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > MaxTags {
		return nil, fmt.Errorf("at most %d tags", MaxTags)
	}
	sort.Strings(out)
	return out, nil
}

// An incomplete list cannot prove that a forbidden tag is absent.
func cleanReceived(in []string) []string {
	if in == nil || len(in) > MaxTags {
		return nil
	}
	out := []string{}
	for _, t := range in {
		if !tagPattern.MatchString(t) || slices.Contains(out, t) {
			return nil
		}
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func readJSON(path string, limit int64, v any) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(http.MaxBytesReader(nil, f, limit)).Decode(v)
}

func writeJSON(dir, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// ReadTags returns an empty list on first use and nil for unverifiable
// storage. A nil result never satisfies a destination requirement.
func ReadTags(dir string) []string {
	var f tagsFile
	if placementRecord(dir, &f, nil) != nil {
		return nil
	}
	if f.Version == 0 {
		return []string{}
	}
	return cleanReceived(f.Tags)
}

func (s *Service) saveTags(tags []string) ([]string, error) {
	clean, err := CleanTags(tags)
	if err != nil {
		return nil, err
	}
	tagsMu.Lock()
	defer tagsMu.Unlock()
	var f tagsFile
	err = placementRecord(s.Config.StateDir, &f, func() error {
		f = tagsFile{Version: 1, Tags: clean}
		return nil
	})
	return clean, err
}

func (s *Service) rules() (map[string]Rule, error) {
	var f rulesFile
	if err := placementRecord(s.Config.StateDir, &f, nil); err != nil {
		return nil, err
	}
	if f.Version == 0 {
		return map[string]Rule{}, nil
	}
	return f.Rules, nil
}

var refPattern = regexp.MustCompile(`^(lxc|compose)/[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func workloadRef(ref string) bool { return refPattern.MatchString(ref) }

// saveRule stores a workload's rule; an empty rule removes it.
func (s *Service) saveRule(ref string, needs, avoid []string) (Rule, error) {
	if !workloadRef(ref) {
		return Rule{}, errors.New("choose an LXC container or a Compose project on this server")
	}
	n, err := CleanTags(needs)
	if err != nil {
		return Rule{}, err
	}
	a, err := CleanTags(avoid)
	if err != nil {
		return Rule{}, err
	}
	for _, t := range n {
		if slices.Contains(a, t) {
			return Rule{}, errors.New("the same placement tag cannot be both needed and avoided")
		}
	}
	tagsMu.Lock()
	defer tagsMu.Unlock()
	var f rulesFile
	rule := Rule{Needs: n, Avoid: a}
	err = placementRecord(s.Config.StateDir, &f, func() error {
		if f.Version == 0 {
			f = rulesFile{Version: 1, Rules: map[string]Rule{}}
		}
		if len(n) == 0 && len(a) == 0 {
			delete(f.Rules, ref)
		} else if _, ok := f.Rules[ref]; !ok && len(f.Rules) >= maxRules {
			return fmt.Errorf("at most %d workloads can have rules", maxRules)
		} else {
			f.Rules[ref] = rule
		}
		return nil
	})
	return rule, err
}

// ruleWords describes a rule for the activity record: fixed words, tags.
func ruleWords(r Rule) string {
	if len(r.Needs) == 0 && len(r.Avoid) == 0 {
		return "none"
	}
	parts := []string{}
	if len(r.Needs) > 0 {
		parts = append(parts, "needs "+strings.Join(r.Needs, ","))
	}
	if len(r.Avoid) > 0 {
		parts = append(parts, "avoid "+strings.Join(r.Avoid, ","))
	}
	return strings.Join(parts, " ")
}

// unmet says why tags do not meet a rule, "" when they do. tags nil means
// the destination did not report its tags.
func unmet(r Rule, tags []string) string {
	if len(r.Needs) == 0 && len(r.Avoid) == 0 {
		return ""
	}
	if tags == nil {
		return "the destination does not report placement tags (offline, or an older MOS NodeControl), so the rule counts as not met"
	}
	var missing, avoided []string
	for _, t := range r.Needs {
		if !slices.Contains(tags, t) {
			missing = append(missing, t)
		}
	}
	for _, t := range r.Avoid {
		if slices.Contains(tags, t) {
			avoided = append(avoided, t)
		}
	}
	parts := []string{}
	if len(missing) > 0 {
		parts = append(parts, "the destination lacks "+strings.Join(missing, ", "))
	}
	if len(avoided) > 0 {
		parts = append(parts, "the destination has "+strings.Join(avoided, ", ")+", which this workload avoids")
	}
	return strings.Join(parts, "; ")
}

type tagsAnswer struct {
	Tags []string `json:"tags"`
}

// answerTags answers a linked server's signed tags request.
func (s *Service) answerTags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	tags := ReadTags(s.Config.StateDir)
	if tags == nil {
		write(w, nil, errPlacementTags)
		return
	}
	write(w, tagsAnswer{Tags: tags}, nil)
}

// destinationTags asks a destination for its tags; nil when it cannot say.
func (s *Service) destinationTags(ctx context.Context, dest string) []string {
	var a tagsAnswer
	if err := s.rpc(ctx, dest, "tags", struct{}{}, &a); err != nil || a.Tags == nil {
		return nil
	}
	return cleanReceived(a.Tags)
}

// checkRule refuses a move whose workload has a rule the destination does
// not meet. Workloads without a rule are not asked about.
func (s *Service) checkRule(ctx context.Context, ref, dest string) error {
	rules, err := s.rules()
	if err != nil {
		return err
	}
	r, ok := rules[ref]
	if !ok {
		return nil
	}
	if why := unmet(r, s.destinationTags(ctx, dest)); why != "" {
		return errors.New("placement rule not met: " + why)
	}
	return nil
}

// auditList is a tag list for the activity record.
func auditList(tags []string) string {
	if len(tags) == 0 {
		return "none"
	}
	return shortDetail(strings.Join(tags, ","))
}

// shortDetail keeps a detail within the activity record's 120 characters.
func shortDetail(v string) string {
	if len(v) > 116 {
		v = strings.TrimRight(v[:116], " ,") + "..."
	}
	return v
}

// PlacementView is what the page reads: this server's tags, its workload
// rules, and each linked server's tags (null when it did not say).
type PlacementView struct {
	Tags    []string            `json:"tags"`
	Rules   map[string]Rule     `json:"rules"`
	Servers map[string][]string `json:"servers"`
}

// ServePlacement answers GET /placement on the local socket. Every linked
// server is observed once (1.5 seconds at most), then those that answer are
// asked for their tags with signed requests, all within 3 seconds, so the
// page's 5-second read is not lost to a server that is off; a server not
// asked is "not reported".
func (s *Service) ServePlacement(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	rules, err := s.rules()
	if err != nil {
		write(w, nil, err)
		return
	}
	out := PlacementView{Tags: ReadTags(s.Config.StateDir), Rules: rules}
	if out.Tags == nil {
		write(w, nil, errPlacementTags)
		return
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		write(w, nil, err)
		return
	}
	end, _ := ctx.Deadline()
	seen, cancelSeen := context.WithDeadline(ctx, observationEnd(time.Now(), end))
	defer cancelSeen()
	out.Servers = s.placementServers(ctx, seen, peers)
	write(w, out, nil)
}

// Reserve half the remaining request for signed tag reads, including
// when the caller has a shorter deadline or the local reads were slow.
func observationEnd(now, end time.Time) time.Time {
	if !end.After(now) {
		return end
	}
	return now.Add(end.Sub(now) / 2)
}

func (s *Service) placementServers(ctx, seen context.Context, peers map[string]federation.Peer) map[string][]string {
	servers := make(map[string][]string, len(peers))
	for _, p := range peers {
		servers[p.NodeID] = nil // not reported until a signed answer arrives
	}
	if ctx.Err() != nil {
		return servers
	}
	var away map[string]time.Duration
	if s.Away != nil {
		var err error
		away, err = s.Away(seen)
		if err != nil {
			return servers
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range peers {
		if s.Away != nil {
			if d, known := away[p.NodeID]; !known || d != 0 {
				continue
			}
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			tags := s.destinationTags(ctx, id)
			mu.Lock()
			if ctx.Err() == nil {
				servers[id] = tags
			}
			mu.Unlock()
		}(p.NodeID)
	}
	wg.Wait()
	return servers
}
