package control

import (
	"context"
	"errors"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

var (
	errSourceProtection      = errors.New("cannot confirm storage protection on the source. Check the workload pool and plugin state before moving")
	errDestinationProtection = errors.New("this move needs verified active LUKS2 storage for the workload and plugin state on the destination")
)

// LXC and Compose use the workload pool for the transfer directory
// and managed data. Templates live in the state directory. Check these
// independently, in addition to the native mount and directory guards.
func (s *Service) transferProtection(ctx context.Context, pin *storagePin) (bool, error) {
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
		if ok, err := s.transferProtection(ctx, pin); err != nil || !ok {
			return errDestinationProtection
		}
	}
	return nil
}

// Never derive a weaker requirement from a replaced pool on a return move.
// Only use this during planning and placement, outside ledger transitions.
func (s *Service) recordedProtection(workload, kind string, protected bool) error {
	if !id(workload) {
		return nil
	}
	_, _, prior, err := s.ledger().Inspect(workload)
	if err != nil {
		return err
	}
	if prior.ProtectedLXC && (kind != "lxc" || !protected) || prior.ProtectedCompose && (kind != "compose" || !protected) {
		return errSourceProtection
	}
	return nil
}

// Called both before irreversible steps and inside runtime actions. No
// ledger reads here. A quarantine or prepare may already hold its lock.
func (r runtimeAdapter) checkProtection(g migration.Grant) error {
	if g.ProtectedLXC && r.p.Kind != "lxc" || g.ProtectedCompose && r.p.Kind != "compose" {
		return migration.ErrAuthority
	}
	if r.p.Kind != "lxc" && r.p.Kind != "compose" {
		return nil
	}
	required := g.Protected()
	saved := r.p.ProtectedLXC || r.p.ProtectedCompose
	if g.Source == r.s.NodeID() {
		protected, err := r.s.transferProtection(r.ctx, r.p.Storage)
		if err != nil || protected != required || saved && !required {
			return errSourceProtection
		}
		return nil
	}
	if saved && !required {
		return errDestinationProtection
	}
	return r.s.destinationProtection(r.ctx, r.p.Storage, required)
}
