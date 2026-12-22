package control

import (
	"context"
	"net"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// The worker can request a stream for its own proposal only. The
// connector never accepts a host address, a URL or a byte budget.
func (s *Service) liveConnector(parent context.Context, p migration.LiveProposal, current func(context.Context) error) vmguard.LiveConnector {
	if s == nil || !s.relayEnabled(vmLiveRelay) || !localLive(parent) || current == nil || s.NodeID == nil {
		return nil
	}
	if _, err := p.Digest(); err != nil {
		return nil
	}
	host, self := s.liveVM, s.NodeID()
	if self != p.Intent.Source && self != p.Intent.Destination {
		return nil
	}
	return func(ctx context.Context, ref string) (net.Conn, error) {
		bound := func() bool {
			return parent.Err() == nil && localLive(ctx) && s.NodeID != nil && s.NodeID() == self && s.liveVM == host &&
				s.relayEnabled(vmLiveRelay)
		}
		valid := func() bool { return bound() && current(ctx) == nil && bound() }
		if !hexID.MatchString(ref) || !valid() {
			return nil, tasks.ErrLiveVM
		}
		conn, err := s.openLiveVMStream(ctx, p.Intent.Source, p.Intent.Destination, ref)
		if err != nil {
			return nil, tasks.ErrLiveVM
		}
		if !valid() {
			conn.Close()
			return nil, tasks.ErrLiveVM
		}
		return conn, nil
	}
}
