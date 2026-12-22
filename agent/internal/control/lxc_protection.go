package control

import (
	"context"
	"errors"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

var (
	errSourceProtection      = errors.New("cannot confirm LXC storage protection on the source. Check the workload pool and plugin state before moving")
	errDestinationProtection = errors.New("this LXC move needs verified active LUKS2 storage for the workload and plugin state on the destination")
)

// LXC uses the selected workload pool for the container and the transfer
// directory, and the state directory for the portable template. Check both
// independently. Existing mount and directory guards still pin the paths.
func (s *Service) lxcProtection(ctx context.Context, pin *storagePin) (bool, error) {
	switch s.protectionCheck(ctx, s.storagePath(pin), "") {
	case mos.DirectDevice:
		return false, nil
	case mos.ActiveLUKS2:
		if s.protectionCheck(ctx, s.Config.StatePoolRoot(), s.Config.StateDir) == mos.ActiveLUKS2 {
			return true, nil
		}
	}
	return false, errSourceProtection
}

func (s *Service) destinationProtection(ctx context.Context, pin *storagePin, required bool) error {
	if required {
		if ok, err := s.lxcProtection(ctx, pin); err != nil || !ok {
			return errDestinationProtection
		}
	}
	return nil
}

// Never derive a weaker requirement from a replaced pool on a return move.
// Only use this during planning and placement, outside ledger transitions.
func (s *Service) recordedProtection(workload string, protected bool) error {
	if protected || !id(workload) {
		return nil
	}
	_, _, prior, err := s.ledger().Inspect(workload)
	if err != nil {
		return err
	}
	if prior.ProtectedLXC {
		return errSourceProtection
	}
	return nil
}

// Called both before irreversible steps and inside runtime actions. No
// ledger reads here. A quarantine or prepare may already hold its lock.
func (r runtimeAdapter) checkProtection(g migration.Grant) error {
	if r.p.Kind != "lxc" {
		if g.ProtectedLXC {
			return migration.ErrAuthority
		}
		return nil
	}
	if g.Source == r.s.NodeID() {
		protected, err := r.s.lxcProtection(r.ctx, r.p.Storage)
		if err != nil || protected != g.ProtectedLXC || r.p.ProtectedLXC && !g.ProtectedLXC {
			return errSourceProtection
		}
		return nil
	}
	if r.p.ProtectedLXC && !g.ProtectedLXC {
		return errDestinationProtection
	}
	return r.s.destinationProtection(r.ctx, r.p.Storage, g.ProtectedLXC)
}
