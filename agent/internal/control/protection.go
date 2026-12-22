package control

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Only the local administrator can request this snapshot. No polling,
// disclosure through health or peer reports, or persistent inventory.
type poolReview struct {
	gate  sync.Mutex
	check func(context.Context, string, string, string) mos.Protection
}

type protectionView struct {
	Identity  mos.Protection `json:"identity"`
	Tasks     mos.Protection `json:"tasks"`
	Transfers mos.Protection `json:"transfers"`
	Logs      mos.Protection `json:"logs"`
	LXC       mos.Protection `json:"lxc"`
}

var errProtection = errors.New("cannot verify the current storage selection. Refresh this server and check again")

func (s *Service) protectionCheck(ctx context.Context, pool, dir string) mos.Protection {
	if ctx.Err() != nil || pool == "" {
		return mos.UnknownProtection
	}
	check := mos.PoolProtection
	if s.protection.check != nil {
		check = s.protection.check
	}
	value := check(ctx, s.Config.MountInfoPath, pool, dir)
	if ctx.Err() == nil && (value == mos.ActiveLUKS2 || value == mos.DirectDevice) {
		return value
	}
	return mos.UnknownProtection
}

func (s *Service) protectionDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	if !s.protection.gate.TryLock() {
		write(w, nil, errProtection)
		return
	}
	defer s.protection.gate.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var result any
	switch req.Action {
	case "pool-protection":
		// Before choosing plugin storage the only input is one existing
		// local pool name. Never take a path or device from a browser.
		selected := func() bool {
			if s.Config.LogPool != "" || len(req.Address) > 255 || !poolName.MatchString(req.Address) {
				return false
			}
			list, err := s.setupPools()
			return err == nil && slices.Contains(list, req.Address)
		}
		if !selected() {
			write(w, nil, errProtection)
			return
		}
		pool := filepath.Join(s.Config.PoolsRoot, req.Address)
		result = struct {
			Pool mos.Protection `json:"pool"`
		}{s.protectionCheck(ctx, pool, "")}
		if !selected() {
			write(w, nil, errProtection)
			return
		}
	case "storage-protection":
		if req.Address != "" || s.Config.NeedsPoolSetup {
			write(w, nil, errProtection)
			return
		}
		result = s.protectionView(ctx)
	default:
		write(w, nil, errProtection)
		return
	}
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	if ctx.Err() != nil {
		write(w, nil, errProtection)
		return
	}
	write(w, result, nil)
}

func (s *Service) protectionView(ctx context.Context) protectionView {
	c := s.Config
	pool := c.PoolMountPath()
	v := protectionView{
		Identity:  s.protectionCheck(ctx, c.StatePoolRoot(), c.StateDir),
		Tasks:     s.protectionCheck(ctx, pool, filepath.Join(pool, ".mos-nodecontrol", "tasks")),
		Transfers: s.protectionCheck(ctx, pool, filepath.Join(pool, ".mos-nodecontrol", "transfers")),
		Logs:      mos.UnknownProtection,
		LXC:       mos.UnknownProtection,
	}
	if s.LogDestination != nil {
		path, fallback := s.LogDestination()
		if fallback {
			v.Logs = "fallback"
		} else if pool != "" && path == filepath.Join(pool, config.PoolLogSubdir, config.LogFileName) {
			status := s.protectionCheck(ctx, pool, filepath.Dir(path))
			if again, fall := s.LogDestination(); !fall && again == path {
				v.Logs = status
			}
		}
	}
	// Check the actual LXC root through the selected pool. A native bind
	// must resolve to the same directory on that pool in both readings.
	pin, err := s.localPin("lxc")
	if err != nil || ctx.Err() != nil {
		return v
	}
	base, err := s.nativeLXCBase(ctx)
	if err != nil || s.checkDirectory(base, pin, nil) != nil {
		return v
	}
	lxcPool := s.storagePath(pin)
	found, err := mos.InspectDirectory(c.MountInfoPath, lxcPool, base)
	if err != nil {
		return v
	}
	status := s.protectionCheck(ctx, lxcPool, filepath.Join(lxcPool, found.Relative))
	again, e := s.localPin("lxc")
	if e != nil || !sameStorage(again, pin) {
		return v
	}
	actual, e := s.nativeLXCBase(ctx)
	if e != nil || actual != base || s.checkDirectory(actual, again, nil) != nil {
		return v
	}
	last, e := mos.InspectDirectory(c.MountInfoPath, lxcPool, actual)
	if e == nil && found == last && ctx.Err() == nil {
		v.LXC = status
	}
	return v
}
