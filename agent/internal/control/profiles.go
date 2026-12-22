package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

func inside(path, dir string) bool {
	return filepath.IsAbs(dir) && strings.HasPrefix(path, filepath.Clean(dir)+string(os.PathSeparator))
}
func (s *Service) checkPaths(ps []Profile) error {
	state := s.Config.StateDir
	var roots []string
	for _, p := range ps {
		if p.Storage != nil && (p.Kind != "lxc" || !p.Storage.valid()) {
			return errStorageApproval
		}
		pool := s.storagePath(p.Storage)
		if pool == "" {
			return errStorageNeeded
		}
		if p.Segment != nil && (p.Kind != "lxc" || !p.Segment.valid() || !bridgeName.MatchString(p.Guest.Network)) {
			return errProfileNetwork
		}
		if len(p.Peers) == 0 {
			return errors.New("profile needs at least one approved peer UUID")
		}
		for _, peer := range p.Peers {
			if !id(peer) || peer == s.NodeID() {
				return errors.New("invalid profile peer UUID")
			}
		}
		if !inside(p.Template, filepath.Join(state, "templates")) || filepath.Clean(p.Template) != p.Template {
			return errors.New("store the approved template beneath the private state directory")
		}
		if p.Guest.Memory == 0 || p.Guest.Archive == 0 || p.Guest.Expanded == 0 || p.Guest.Network == "" {
			return errors.New("memory, archive, expanded size and network are required")
		}
		for _, path := range []string{p.Data, p.Definition} {
			if filepath.Clean(path) != path || !inside(path, pool) || path == state || inside(path, state) || inside(state, path) || (path == filepath.Join(pool, ".mos-nodecontrol") || inside(path, filepath.Join(pool, ".mos-nodecontrol"))) {
				return errors.New("workload paths must be separate from private state and beneath the selected pool")
			}
			for _, old := range roots {
				if old == path || inside(old, path) || inside(path, old) {
					return errors.New("overlapping workload paths")
				}
			}
			roots = append(roots, path)
		}
	}
	return nil
}

// Register adds a new local profile. An existing workload or name cannot be
// redefined by an API caller once its placement and start gate were approved.
func (s *Service) RegisterProfile(w http.ResponseWriter, r *http.Request) {
	if e := s.ready(); e != nil {
		write(w, nil, e)
		return
	}
	var p Profile
	if e := decode(http.MaxBytesReader(w, r.Body, 16384), &p); e != nil {
		write(w, nil, e)
		return
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := s.checkStorage(r.Context(), p); err != nil {
		write(w, nil, err)
		return
	}
	if p.Segment != nil {
		if err := s.checkSourceNetwork(p); err != nil {
			write(w, nil, err)
			return
		}
	}
	err := s.addProfile(p)
	if err == nil {
		s.audit(audit.ProfileApproved, audit.Console, p.ID, "")
	}
	write(w, p.ID, err)
}

// The caller holds runtimeMu. Identical registrations are safe to retry.
func (s *Service) addProfile(p Profile) error {
	ps, e := s.profiles()
	if e != nil {
		return e
	}
	for _, old := range ps {
		if reflect.DeepEqual(old, p) {
			return nil
		}
	}
	return s.saveProfiles(append(ps, p))
}
func ceilingMiB(bytes uint64) uint64 {
	if bytes == 0 {
		return 0
	}
	return 1 + ((bytes - 1) >> 20)
}

// validStorageIncrease checks the increase-storage action. Memory is
// optional (0: unchanged), so pages and nodecontrol-ctl callers that send
// only the two storage limits keep working.
func validStorageIncrease(q Command) bool {
	return id(q.Workload) && q.Archive > 0 && q.Archive <= 1<<30 && q.Expanded > 0 && q.Expanded <= 1<<30 && q.Memory <= 1<<30
}

// Only a local administrator may increase a node's approved storage limits
// and its saved memory figure (D-084). Every figure can only go up. Paths,
// network, peers and ownership stay bound to the profile.
//
// Raising the saved memory figure is safe: it sets no limit on the workload.
// It is what this server asks a destination's free-memory check for, and
// what a destination reserves for the workload while it is prepared there;
// a larger figure only makes that check stricter and reserves more. It can
// never be lowered here. Like the storage limits, the figure is part of the
// profile both servers saved when the workload was prepared, so preparation
// and the move refuse until it is raised on the source and on a destination
// that already has the workload prepared (profileDifference, and transfer in move.go).
func (s *Service) increaseStorage(ctx context.Context, q Command) error {
	if !validStorageIncrease(q) {
		return errors.New("invalid workload or storage limits")
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := s.writeAuthority(ctx, ""); err != nil {
		return err
	}
	profiles, err := s.profiles()
	if err != nil {
		return err
	}
	for i := range profiles {
		p := &profiles[i]
		if p.ID != q.Workload {
			continue
		}
		archive, expanded := q.Archive<<20, q.Expanded<<20
		if archive < p.Guest.Archive || expanded < p.Guest.Expanded {
			return errors.New("updated limits must be at least as large as both existing limits")
		}
		// The page shows the saved figure rounded up to whole MiB; that same
		// figure sent back means unchanged.
		memory := p.Guest.Memory
		if q.Memory > 0 && q.Memory != ceilingMiB(p.Guest.Memory) {
			if q.Memory<<20 < p.Guest.Memory {
				return fmt.Errorf("the saved memory figure can only be raised: enter at least the saved %d MiB", ceilingMiB(p.Guest.Memory))
			}
			memory = q.Memory << 20
		}
		if archive == p.Guest.Archive && expanded == p.Guest.Expanded && memory == p.Guest.Memory {
			return nil
		}
		p.Guest.Archive, p.Guest.Expanded, p.Guest.Memory = archive, expanded, memory
		return s.saveProfiles(profiles)
	}
	return errors.New("local migration profile unavailable")
}

func (s *Service) saveProfiles(ps []Profile) error {
	if e := s.validateProfiles(ps); e != nil {
		return e
	}
	file, e := os.CreateTemp(s.Config.StateDir, ".profiles-")
	if e != nil {
		return e
	}
	defer os.Remove(file.Name())
	if e = json.NewEncoder(file).Encode(ps); e == nil {
		e = file.Sync()
	}
	closeErr := file.Close()
	if e == nil {
		e = closeErr
	}
	if e == nil {
		e = os.Rename(file.Name(), filepath.Join(s.Config.StateDir, "profiles.json"))
	}
	if e == nil {
		e = syncDir(s.Config.StateDir)
	}
	return e
}

// The owner can select another enrolled destination without assigning a new
// workload identity or changing its registered local paths.
func (s *Service) placementID(kind, name, initial string) (string, error) {
	ps, e := s.profiles()
	if e != nil {
		return "", e
	}
	for _, p := range ps {
		if p.Kind == kind && p.Name == name {
			if p.ID != initial && !s.ledger().MayStart(p.ID) {
				return "", errors.New("only the current owner can prepare another destination")
			}
			return p.ID, nil
		}
	}
	return initial, nil
}
func (s *Service) addPlacement(p Profile, source bool, route string) error {
	ps, e := s.profiles()
	if e != nil {
		return e
	}
	for i, old := range ps {
		if old.ID != p.ID {
			continue
		}
		wanted := p.Peers[0]
		original := old
		p.Peers = old.Peers
		// The local administrator has labelled a bridge that was already
		// prepared by name. Pin it on the next otherwise identical
		// preparation, keeping all local paths, budgets and peer checks.
		upgrade := old.Segment == nil && p.Segment != nil && p.Kind == "lxc"
		if upgrade {
			if err := s.checkSourceNetwork(p); err != nil {
				return err
			}
			old.Segment = p.Segment
			ps[i].Segment = p.Segment
		}
		if p.ProtectedLXC && !old.ProtectedLXC && p.Kind == "lxc" {
			// Add the stronger requirement only to an otherwise identical
			// preparation. A later direct placement cannot clear it.
			old.ProtectedLXC, ps[i].ProtectedLXC, upgrade = true, true, true
		}
		if p.ProtectedCompose && !old.ProtectedCompose && p.Kind == "compose" {
			old.ProtectedCompose, ps[i].ProtectedCompose, upgrade = true, true, true
		}
		if !reflect.DeepEqual(p, old) {
			return profileDifference(p, old)
		}
		if slices.Contains(old.Peers, wanted) {
			if upgrade {
				return s.saveProfiles(ps)
			}
			return nil
		}
		detail := "destination added"
		if !source {
			pending, ok := s.pendingReturn(original, wanted)
			if !ok || pending.revision != route || !s.returns.take(p.ID, wanted, route, time.Now()) {
				return errReturnPeer
			}
			detail = "direct return prepared"
		} else if !s.ledger().MayStart(p.ID) {
			return errReturnPeer
		}
		ps[i].Peers = append(old.Peers, wanted)
		err := s.saveProfiles(ps)
		if err == nil {
			s.audit(audit.ProfileApproved, audit.Administrator, p.ID, detail)
		}
		return err
	}
	if route != "" {
		return errReturnState
	}
	err := s.addProfile(p)
	if err == nil {
		s.audit(audit.ProfileApproved, audit.Administrator, p.ID, "")
	}
	return err
}

// profileDifference says why a new profile differs from the saved one: only
// in its budgets (with both sets of figures), or in its local settings. The
// refusal is the same either way; only the words say which.
func profileDifference(p, old Profile) error {
	same := p
	same.Guest.Memory, same.Guest.Archive, same.Guest.Expanded = old.Guest.Memory, old.Guest.Archive, old.Guest.Expanded
	if reflect.DeepEqual(same, old) {
		return fmt.Errorf("existing profile uses different budgets: this server saved %d MiB memory, %d MiB archive and %d MiB expanded for it, the request asked for %d, %d and %d MiB",
			ceilingMiB(old.Guest.Memory), ceilingMiB(old.Guest.Archive), ceilingMiB(old.Guest.Expanded),
			ceilingMiB(p.Guest.Memory), ceilingMiB(p.Guest.Archive), ceilingMiB(p.Guest.Expanded))
	}
	return errors.New("existing profile uses different local settings")
}

// savedProfile is this server's move profile for a workload, or nil when
// it has none. Its budgets are what this server's administrator approved
// when the workload was first prepared here (D-083).
func (s *Service) savedProfile(kind, name string) (*Profile, error) {
	ps, err := s.profiles()
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.Kind == kind && p.Name == name {
			return &p, nil
		}
	}
	return nil, nil
}

func (s *Service) placementProof(w http.ResponseWriter, r *http.Request, peer string) {
	var q struct{ ID, Name, Kind string }
	if err := decode(http.MaxBytesReader(w, r.Body, 1024), &q); err != nil {
		write(w, nil, err)
		return
	}
	p, e := s.profile(q.ID, peer)
	write(w, e == nil && s.ledger().MayStart(q.ID) && p.Kind == q.Kind && p.Name == q.Name, e)
}
func (s *Service) verifyOrigin(ctx context.Context, actor, workload, name, kind, fresh string) error {
	if workload == fresh {
		return nil
	}
	var ok bool
	e := s.rpc(ctx, actor, "placement-proof", map[string]string{"id": workload, "name": name, "kind": kind}, &ok)
	if e != nil || !ok {
		return errors.New("source did not confirm ownership of the existing workload")
	}
	return nil
}
