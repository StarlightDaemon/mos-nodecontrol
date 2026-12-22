package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

const (
	reviewLifetime = 5 * time.Minute
	maxReviews     = 128
)

var (
	errPlanRequired   = errors.New("an automatic move requires a current, unused review by this administrator. Choose Plan the move again on the same server")
	errPlanChanged    = errors.New("the workload, mapping or available resources changed. No preparation started. Choose Plan the move again")
	errMappingChanged = errors.New("the reviewed workload, pool or network changed during preparation. Check both servers and choose Plan the move again")
	errBackupsChanged = errors.New("the MOS backup listing changed or became unavailable. Check backups and choose Plan the move again")
)

// The identifier in task history is a lookup key, never permission to move.
// Reopening an old task or restarting the service cannot restore a review.
type moveReviews struct {
	mu    sync.Mutex
	items map[string]moveReview
}

type moveReview struct {
	until                                             time.Time
	actor, requester, source, destination, kind, name string
	requestedRoot, bind                               string
	memory, archive, expanded                         uint64
	memoryAvailable                                   uint64
	proof                                             planProof
}

type planProof struct {
	backups                                 inventory.BackupList
	permission                              string
	definition, mapping                     string
	workload, source, destination, network  string
	composeSpec                             string
	state, memoryFrom                       string
	stoppedLXC, autostart, protectedStorage bool
}

func definitionHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// A stopped LXC would be started on the destination. Show this before
// consent and reject a state change between review and execution.
func (s *Service) reviewSource(ctx context.Context, p *MovePlan) {
	if !p.reviewable() {
		return
	}
	p.proof.permission = callerReview(ctx)
	state := "running" // the Compose planner already verifies this in MOS
	if p.Kind == "lxc" {
		state = ""
		view := s.readInventory(ctx)
		if view.Status == "ok" {
			for _, w := range view.Items {
				if w.Name == p.Name && w.Kind == p.Kind {
					state = strings.ToLower(w.State)
					break
				}
			}
		}
		if state != "running" && state != "stopped" {
			p.Blocked, p.Ready = "MOS could not confirm a running or stopped container on the source. Check its state and plan again.", false
			return
		}
		if native, err := s.currentLXC(ctx, p.Name); err != nil || native != state {
			p.Blocked, p.Ready = "MOS and LXC could not confirm the same state. Check this container on the source and plan again.", false
			return
		}
		if state == "stopped" {
			if !p.proof.stoppedLXC {
				p.Blocked, p.Ready = "Update the destination so it can install this container without starting it.", false
				return
			}
			if p.proof.autostart {
				p.Blocked, p.Ready = "The stopped container has autostart enabled. Disable autostart in MOS and plan again.", false
				return
			}
			p.Stop = "The container will stay stopped on the destination. Choose Start there when ready."
			p.OnDestination[len(p.OnDestination)-1] = "after the move: the container's data and configuration, with the container stopped"
		}
	}
	p.SourceState, p.proof.state, p.proof.memoryFrom = state, state, p.MemoryFrom
	pin, err := s.localPin(p.Kind)
	if err != nil {
		p.Blocked, p.Ready = err.Error(), false
		return
	}
	space, err := mos.Space(s.storagePath(pin))
	if n := s.hooks().space; n > 0 {
		space = &mos.PoolSpace{Available: n}
		err = nil
	}
	if err != nil || *p.ArchiveMiB > space.Available>>20 {
		p.Blocked, p.Ready = "The source pool needs enough free space for the archive. Check the pool and plan again.", false
	}
}

// Keep the mount record and network identifiers on the node that owns
// them. Compare only the network named by the guest, never a caller path.
func (s *Service) mappingRevision(kind, network string) string {
	choice, err := s.localStorage(kind)
	if err != nil {
		return ""
	}
	var pin *storagePin
	if choice != nil {
		pin = &choice.Pin
	}
	pool := s.storagePath(pin)
	mount := mos.Ext4MountIdentity(s.Config.MountInfoPath, pool)
	if mount == "" {
		return ""
	}
	parts := []string{pool, mount}
	if pin != nil {
		parts = append(parts, pin.Identity, choice.Revision)
	}
	if kind == "lxc" {
		if network == "" || network == "." || network == ".." || strings.ContainsAny(network, "/\x00") || len(network) > 15 {
			return ""
		}
		dir := filepath.Join(s.root(s.hooks().net, "/sys/class/net"), network)
		parts = append(parts, network)
		book, err := s.segments()
		if err != nil {
			return ""
		}
		if entry, ok := book.find(network); ok {
			if s.verifyBinding(entry) != nil {
				return ""
			}
			parts = append(parts, entry.Segment.Label, entry.Identity, entry.Revision)
		}
		for _, field := range []string{"address", "ifindex", "iflink", "mtu", "master/ifindex", "bridge/vlan_filtering"} {
			value, err := readSmall(filepath.Join(dir, field), int64(os.Getpagesize()))
			if field == "address" && (err != nil || len(value) == 0) {
				return ""
			}
			parts = append(parts, strings.TrimSpace(string(value)))
		}
	}
	return definitionHash([]byte(strings.Join(parts, "\x00")))
}

// The measurement may fluctuate inside the approved limits. Validate
// those limits again on both hosts, while comparing stable settings.
func stablePlanHash(source string, roots []string, saved *Profile, rule Rule, ask planAsk, facts planFacts) string {
	ask.Guest.Memory, ask.Guest.Archive, ask.Guest.Expanded = 0, 0, 0
	facts.Memory, facts.Space, facts.Reasons = 0, 0, nil
	data, err := json.Marshal([]any{source, roots, saved, rule, ask, facts})
	if err != nil {
		return ""
	}
	return definitionHash(data)
}

func (p MovePlan) reviewable() bool {
	if p.HostNeeds != nil || p.Blocked != "" || p.proof.mapping == "" || p.proof.definition == "" || p.SizeMiB == nil || p.ArchiveMiB == nil || p.ExpandedMiB == nil {
		return false
	}
	for _, t := range p.Ties {
		if t.Refused {
			return false
		}
	}
	for _, c := range p.Checks {
		if !c.OK && c.MemoryAvailableMiB == 0 {
			return false
		}
	}
	return true
}

func (r *moveReviews) issue(actor string, q Command, p *MovePlan, now time.Time) {
	if !p.reviewable() || p.proof.state == "" {
		return
	}
	v := moveReview{until: now.Add(reviewLifetime), actor: actor, requester: q.RequestedBy, source: q.Node, destination: q.Destination,
		kind: q.Kind, name: q.Name, requestedRoot: q.DataRoot, bind: p.BindDirectory, archive: *p.ArchiveMiB, expanded: *p.ExpandedMiB, proof: p.proof}
	if p.MemoryMiB != nil {
		v.memory = *p.MemoryMiB
	} else {
		for _, check := range p.Checks {
			if check.MemoryAvailableMiB > 0 {
				v.memoryAvailable = check.MemoryAvailableMiB
			}
		}
		if v.memoryAvailable == 0 {
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = make(map[string]moveReview)
	}
	var oldest string
	for k, w := range r.items {
		if !now.Before(w.until) {
			delete(r.items, k)
			continue
		}
		if oldest == "" || w.until.Before(r.items[oldest].until) {
			oldest = k
		}
	}
	if len(r.items) >= maxReviews {
		delete(r.items, oldest)
	}
	p.ReviewID, p.ReviewUntil = uuid.NewString(), v.until.UTC().Format(time.RFC3339Nano)
	r.items[p.ReviewID] = v
}

// A different operator or an altered command cannot consume the review.
// Claim it before network I/O so concurrent confirmations cannot both win.
func (r *moveReviews) take(actor string, q Command, now time.Time) (moveReview, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.items[q.ReviewID]
	if !ok || !now.Before(v.until) || actor != v.actor || q.RequestedBy != v.requester || q.Node != v.source ||
		q.Kind != v.kind || q.Name != v.name || q.Destination != v.destination || q.DataRoot != v.bind ||
		(v.memory != 0 && q.Memory != v.memory) || (v.memory == 0 && q.Memory > v.memoryAvailable) ||
		q.Archive != v.archive || q.Expanded != v.expanded {
		return moveReview{}, errPlanRequired
	}
	delete(r.items, q.ReviewID)
	return v, nil
}

func (s *Service) verifyReview(ctx context.Context, actor string, q *Command) error {
	if !validPlan(*q) || q.Node != s.NodeID() || !id(q.ReviewID) {
		return errPlanRequired
	}
	v, err := s.reviews.take(actor, *q, time.Now())
	if err != nil {
		return err
	}
	original := *q
	original.Operation, original.DataRoot = "plan", v.requestedRoot
	p, err := s.inspectPlan(ctx, original, q)
	if err == nil {
		s.reviewSource(ctx, &p)
	}
	if err == nil && p.Kind == "lxc" && p.Ready && p.proof.backups != v.proof.backups {
		return errBackupsChanged
	}
	if err != nil || !p.Ready || !p.reviewable() || p.proof != v.proof || p.BindDirectory != v.bind || !time.Now().Before(v.until) {
		return errPlanChanged
	}
	if err = s.writeAuthority(ctx, q.Destination); err != nil {
		return err
	}
	q.review = &v.proof
	return nil
}
