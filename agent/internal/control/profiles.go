package control

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

func inside(path, dir string) bool {
	return filepath.IsAbs(dir) && strings.HasPrefix(path, filepath.Clean(dir)+string(os.PathSeparator))
}
func (s *Service) checkPaths(ps []Profile) error {
	pool, state := s.Config.PoolMountPath(), s.Config.StateDir
	var roots []string
	for _, p := range ps {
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
	write(w, p.ID, s.addProfile(p))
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
	ps = append(ps, p)
	if e = s.validateProfiles(ps); e != nil {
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
