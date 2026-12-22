package vmguard

import (
	"context"
	"net"
	"path/filepath"
	"sync"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// LiveEndpoint runs inside one trusted worker, outside libvirt hooks.
// The approval must come from local protected storage. The invoker
// maintains native exclusion throughout and supplies only data sockets.
// No management connection or peer-chosen socket path is accepted.
type LiveEndpoint struct {
	Name     string                 `json:"-"`
	Reader   DomainReader           `json:"-"`
	Approval migration.LiveApproval `json:"-"`
}

func (LiveEndpoint) String() string     { return "[local VM data endpoint]" }
func (e LiveEndpoint) GoString() string { return e.String() }

const nativeRoot = "/run/mos-nodecontrol-live"

// These are expected names only. This package neither creates the
// directory nor listens or dials. The provider must hold the protected
// request directory and verify that both paths are dedicated to this job.
func socketPaths(root, request string) (string, string, error) {
	if !canonical(request) || root == "/" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", "", ErrObservation
	}
	base := filepath.Join(root, request)
	state, disk := filepath.Join(base, "state"), filepath.Join(base, "disk")
	if len(state) > 107 {
		return "", "", ErrObservation
	}
	return state, disk, nil
}

func (e LiveEndpoint) Send(ctx context.Context, stream migration.LiveStream, paths vmchannel.DataPaths) error {
	defer stream.Discard()
	return e.run(ctx, true, paths, func(p processProof, a migration.LiveApproval, checked vmchannel.DataPaths) error {
		return p.guard.SendLiveData(ctx, a, stream, checked)
	})
}

func (e LiveEndpoint) Receive(ctx context.Context, slot migration.LiveSlot, isolated func() error, paths vmchannel.DataPaths) error {
	return e.run(ctx, false, paths, func(p processProof, a migration.LiveApproval, checked vmchannel.DataPaths) error {
		return p.guard.ReceiveLiveData(ctx, a, slot, p.binding, isolated, checked)
	})
}

type localTransfer func(processProof, migration.LiveApproval, vmchannel.DataPaths) error

func (e LiveEndpoint) run(ctx context.Context, source bool, paths vmchannel.DataPaths, transfer localTransfer) error {
	h, err := localRecovery(e.Reader)
	if err != nil {
		paths.Close()
		return ErrObservation
	}
	return h.runTransfer(ctx, e.Name, source, e.Approval, paths, transfer)
}

func (h recoveryHost) runTransfer(ctx context.Context, name string, source bool, a migration.LiveApproval, paths vmchannel.DataPaths, transfer localTransfer) error {
	delegated := false
	defer func() {
		if !delegated {
			paths.Close()
		}
	}()
	state, disk, err := socketPaths(nativeRoot, a.Request)
	if _, bounded := ctx.Deadline(); err != nil || !bounded || a.Current == nil || transfer == nil || paths.State.Open == nil || paths.Disk.Open == nil {
		return ErrObservation
	}
	if ctx.Err() != nil || a.Current(ctx, a.Request, a.Initiator, a.Plan) != nil {
		return ErrObservation
	}
	err = h.withProcess(ctx, name, !source, func(p processProof) error {
		if p.match(a.Plan, source) != nil || p.recheck(ctx) != nil {
			return ErrObservation
		}
		// Serialize the two full observations. Opening one socket must
		// never wait for the other native socket to connect.
		var mu sync.Mutex
		paths.State = p.protect(paths.State, state, source, &mu)
		paths.Disk = p.protect(paths.Disk, disk, source, &mu)
		original := a.Current
		a.Current = func(ctx context.Context, request, actor string, plan migration.LivePlan) error {
			if original(ctx, request, actor, plan) != nil || !p.peer.handle.alive() {
				return ErrObservation
			}
			return ctx.Err()
		}
		delegated = true
		return transfer(p, a, paths)
	})
	if err != nil {
		return ErrObservation
	}
	return nil
}

func (p processProof) match(plan migration.LivePlan, source bool) error {
	node := plan.Destination
	if source {
		node = plan.Source
	}
	layout, err := p.definition.LiveLayout(p.guest.Approval)
	if err != nil || layout != plan.Layout || p.guest.Approval.Bytes != plan.Bytes ||
		p.guest.Workload != plan.Workload || p.scope.set.ledger.Node != node {
		return ErrObservation
	}
	if source {
		if _, err := p.guard.WatchNative(p.binding); err != nil {
			return ErrObservation
		}
	}
	return nil
}

func (p processProof) protect(path vmchannel.DataPath, name string, source bool, mu *sync.Mutex) vmchannel.DataPath {
	open := path.Open
	path.Open = func(ctx context.Context) (*net.UnixConn, error) {
		if ctx.Err() != nil || !p.peer.handle.alive() {
			return nil, ErrObservation
		}
		conn, err := open(ctx)
		if conn == nil {
			return nil, ErrObservation
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil || ctx.Err() != nil || p.peer.verify(conn, name, source) != nil || p.recheck(ctx) != nil ||
			p.peer.verify(conn, name, source) != nil || ctx.Err() != nil {
			_ = conn.Close()
			return nil, ErrObservation
		}
		return conn, nil
	}
	return path
}
