package vmguard

import (
	"context"
	"net"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// NativeCopy must already hold independent exclusion of other clients,
// every other writer and any independent start or resume, including
// other processes using the same runtime UID. Check is a bounded local
// assertion safe under the ledger lock. Bind receives only dedicated
// data paths and must honor cancellation. Released proves neither path
// can be used again. No native driver is installed by these helpers.
type NativeCopy interface {
	Check() error
	Bind(ctx context.Context, statePath, diskPath string) error
	Released(ctx context.Context) error
}

func (e LiveEndpoint) Send(ctx context.Context, stream migration.LiveStream, wires vmchannel.DataPaths, job NativeCopy) error {
	defer stream.Discard()
	return e.withSockets(ctx, true, wires, job, func(v migration.VMGuard) error {
		return v.CheckSendSockets(ctx, e.Approval, stream)
	}, func(endpoint LiveEndpoint, paths vmchannel.DataPaths) error {
		return endpoint.send(ctx, stream, paths)
	})
}

func (e LiveEndpoint) Receive(ctx context.Context, slot migration.LiveSlot, wires vmchannel.DataPaths, job NativeCopy) error {
	return e.withSockets(ctx, false, wires, job, func(v migration.VMGuard) error {
		return v.CheckReceiveSockets(ctx, e.Approval, slot)
	}, func(endpoint LiveEndpoint, paths vmchannel.DataPaths) error {
		return endpoint.receive(ctx, slot, job.Check, paths)
	})
}

type dataTransfer func(LiveEndpoint, vmchannel.DataPaths) error

func (e LiveEndpoint) withSockets(ctx context.Context, source bool, wires vmchannel.DataPaths, job NativeCopy, check func(migration.VMGuard) error, transfer dataTransfer) error {
	host, err := localLaunchHost()
	if err != nil || e.Reader == nil || !vmName.MatchString(e.Name) {
		wires.Close()
		return ErrObservation
	}
	scope, err := host.scope()
	if err != nil {
		wires.Close()
		return ErrObservation
	}
	defer scope.close()
	guest, guard, err := scope.approved(e.Name)
	if err != nil || guest.Workload != e.Approval.Plan.Workload || guest.Approval.Bytes != e.Approval.Plan.Bytes ||
		!e.Approval.Plan.MatchesStorage(source, guest.Approval.Encrypted) {
		wires.Close()
		return ErrObservation
	}
	root := socketRoot{host.system, nativeRoot}
	return e.runSockets(ctx, root, source, guest.Approval.RuntimeUID, scope.set.gid, wires, job, func() error {
		if check(guard) != nil || scope.recheck() != nil {
			return ErrObservation
		}
		return nil
	}, transfer)
}

func (e LiveEndpoint) runSockets(ctx context.Context, r socketRoot, source bool, uid, gid uint32, wires vmchannel.DataPaths, job NativeCopy, check func() error, transfer dataTransfer) error {
	owned := true
	defer func() {
		if owned {
			wires.Close()
		}
	}()
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) || ctx.Err() != nil || job == nil || check == nil || transfer == nil || e.Approval.Current == nil ||
		uid == 0 || uid >= 65534 || uid == r.host.uid || gid == 0 || gid >= 65534 || gid == r.host.gid ||
		wires.State.Wire == nil || wires.Disk.Wire == nil || wires.State.Open != nil || wires.Disk.Open != nil ||
		wires.State.Limit == 0 || wires.State.Limit >= 1<<53 || wires.Disk.Limit < e.Approval.Plan.Bytes || wires.Disk.Limit >= 1<<53 ||
		check() != nil || job.Check() != nil || ctx.Err() != nil {
		return ErrObservation
	}
	p, err := r.prepare(e.socketRequest(uid, gid, source))
	if err != nil {
		return ErrObservation
	}
	defer func() { _ = p.close(nil) }()
	// The local approval check may be waiting for the ledger. Access
	// must end even if that check has not yet returned.
	stop := p.revokeOnCancel(ctx)
	defer stop()
	if check() != nil || job.Check() != nil || ctx.Err() != nil || p.bind(ctx, job, check) != nil ||
		(!source && p.seal() != nil) || ctx.Err() != nil || check() != nil || job.Check() != nil || p.current() != nil || ctx.Err() != nil {
		return ErrObservation
	}

	original := e.Approval.Current
	e.Approval.Current = func(ctx context.Context, request, actor string, plan migration.LivePlan) error {
		if original(ctx, request, actor, plan) != nil || job.Check() != nil || p.current() != nil {
			return ErrObservation
		}
		return ctx.Err()
	}
	wires.State.Open = func(ctx context.Context) (*net.UnixConn, error) { return p.open(ctx, &p.ends[0]) }
	wires.Disk.Open = func(ctx context.Context) (*net.UnixConn, error) { return p.open(ctx, &p.ends[1]) }
	owned = false
	if transfer(e, wires) != nil || ctx.Err() != nil || e.Approval.Current(ctx, e.Approval.Request, e.Approval.Initiator, e.Approval.Plan) != nil {
		return ErrObservation
	}
	return p.close(func() error {
		if ctx.Err() != nil || job.Check() != nil || job.Released(ctx) != nil {
			return ErrObservation
		}
		return ctx.Err()
	})
}

func (p *socketPair) revokeOnCancel(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = p.close(nil)
		close(done)
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

// A caller cancels ctx immediately on loss of its native reservation.
// Also check during a silent bind. Revoke the directory before waiting
// for a cancelled native operation to return.
func (p *socketPair) bind(parent context.Context, job NativeCopy, check func() error) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	stop := p.revokeOnCancel(ctx)
	defer stop()
	if !p.bindingOK() || ctx.Err() != nil {
		return ErrObservation
	}
	state, disk := p.dir.path("mem"), p.dir.path("disk")
	done := make(chan error, 1)
	go func() { done <- job.Bind(ctx, state, disk) }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if err != nil || ctx.Err() != nil {
				return ErrObservation
			}
			return nil
		case <-tick.C:
			if job.Check() == nil && check() == nil && ctx.Err() == nil && p.bindingOK() {
				continue
			}
		case <-ctx.Done():
		}
		cancel()
		_ = p.close(nil)
		<-done
		return ErrObservation
	}
}
