package vmguard

import (
	"context"
	"errors"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// Local recovery runs outside libvirt and outside peer request handlers.
// No time limit, notification or absent PID file is a process exit.
type recoveryHost struct {
	host     launchHost
	reader   DomainReader
	daemon   func() (launchProcess, error)
	pid      func(string) (int, error)
	identity func(int, uint32, uint32) (uint64, error)
	running  func(Definition, Approval, uint32, int) (Registration, error)
	absent   func(string) bool
}

func localRecovery(reader DomainReader) (recoveryHost, error) {
	host, err := localLaunchHost()
	if err != nil || reader == nil {
		return recoveryHost{}, ErrObservation
	}
	return recoveryHost{host, reader, localDaemon,
		func(name string) (int, error) { return processFile(guestPIDPath(name)) },
		processIdentity, host.system.runningFile,
		func(name string) bool { _, err := os.Lstat(guestPIDPath(name)); return errors.Is(err, os.ErrNotExist) },
	}, nil
}

// WatchExit attaches to an already running, locally approved process.
// Cancellation or missing evidence preserves the reservation. This call
// never starts, stops, hands over or grants execution of a VM.
func WatchExit(ctx context.Context, reader DomainReader, name string) error {
	return WatchExitReady(ctx, reader, name, nil)
}

// WatchExitReady reports attachment only after checking the catalog, the
// admitted attempt and the running process twice. The notification cannot
// release a hold. Keep observing even if its recipient disconnects.
func WatchExitReady(ctx context.Context, reader DomainReader, name string, ready func()) error {
	h, err := localRecovery(reader)
	if err != nil {
		return err
	}
	return h.watchReady(ctx, name, ready)
}

func (h recoveryHost) watchReady(ctx context.Context, name string, ready func()) error {
	return h.watchWith(ctx, name, func(handle lifetime, ctx context.Context) error {
		if ctx.Err() != nil || !handle.alive() {
			return ErrObservation
		}
		if ready != nil {
			ready()
		}
		return handle.wait(ctx)
	})
}

func (h recoveryHost) watchWith(ctx context.Context, name string, wait func(lifetime, context.Context) error) error {
	return h.withProcess(ctx, name, false, func(p processProof) error {
		watch, err := p.guard.WatchNative(p.binding)
		if err != nil || p.recheck(ctx) != nil {
			return ErrObservation
		}
		if err := wait(p.peer.handle, ctx); err != nil {
			return err
		}
		if err := watch.RecordObservedExit(ctx, func() error {
			if ctx.Err() != nil || p.scope.recheck() != nil {
				return ErrObservation
			}
			return p.peer.handle.exited()
		}); err != nil {
			return ErrObservation
		}
		return nil
	})
}

// A receiving VM must be independently observed in a migration pause.
// Keep this separate from the ordinary running and stopped checks.
type incomingReader interface {
	ObserveIncomingVM(context.Context, string, string) (LocalState, error)
}

// Valid only inside withProcess. Never pass the scope or process
// descriptor to a peer, a task record or a later background job.
type processProof struct {
	scope      launchScope
	guest      LaunchGuest
	guard      migration.VMGuard
	peer       nativePeer
	started    uint64
	definition Definition
	binding    [32]byte
	recheck    func(context.Context) error
}

func (processProof) String() string     { return "[private VM observation]" }
func (p processProof) GoString() string { return p.String() }

func (h recoveryHost) withProcess(ctx context.Context, name string, incoming bool, use func(processProof) error) error {
	if ctx.Err() != nil || !vmName.MatchString(name) {
		return ErrObservation
	}
	scope, err := h.host.scope()
	if err != nil {
		return ErrObservation
	}
	defer scope.close()
	g, guard, err := scope.approved(name)
	if err != nil {
		return ErrObservation
	}
	a, gid := g.Approval, scope.set.gid
	daemon, err := h.daemon()
	if err != nil || !daemon.valid() || daemon.Boot != h.host.boot {
		return ErrObservation
	}
	pid, err := h.pid(name)
	if err != nil {
		return ErrObservation
	}
	handle, err := openLifetime(pid)
	if err != nil {
		return ErrObservation
	}
	defer handle.close()
	since, err := h.identity(pid, a.RuntimeUID, gid)
	if err != nil || since == 0 {
		return ErrObservation
	}
	observe := func(ctx context.Context) (LocalState, error) {
		if incoming {
			reader, ok := h.reader.(incomingReader)
			if !ok {
				return LocalState{}, ErrObservation
			}
			return reader.ObserveIncomingVM(ctx, a.Name, a.UUID)
		}
		return h.reader.ObserveVM(ctx, a.Name, a.UUID, true)
	}
	check := func(ctx context.Context) (string, Definition, error) {
		state, e := observe(ctx)
		if e != nil {
			return "", Definition{}, ErrObservation
		}
		d, e := state.VerifiedDefinition(a, gid, true)
		if e != nil {
			return "", Definition{}, ErrObservation
		}
		current, e := h.running(d, a, gid, pid)
		if e != nil || g.Registration.Check(current) != nil {
			return "", Definition{}, ErrObservation
		}
		now, ep := h.pid(name)
		start, ei := h.identity(pid, a.RuntimeUID, gid)
		service, ed := h.daemon()
		if ep != nil || ei != nil || ed != nil || now != pid || start != since || service != daemon || scope.recheck() != nil || !handle.alive() || ctx.Err() != nil {
			return "", Definition{}, ErrObservation
		}
		return state.Instance, d, nil
	}
	id, d, err := check(ctx)
	if err != nil {
		return ErrObservation
	}
	return use(processProof{scope: scope, guest: g, guard: guard, peer: nativePeer{pid, a.RuntimeUID, gid, handle},
		started: since, definition: d, binding: daemon.binding(id, gid), recheck: func(ctx context.Context) error {
			if again, fresh, e := check(ctx); e != nil || again != id || fresh != d {
				return ErrObservation
			}
			return nil
		}})
}

// StoppedAttempt identifies the exact current attempt for local review.
// It grants no permission. A new attempt or an intervening admission
// invalidates the returned value.
func StoppedAttempt(ctx context.Context, reader DomainReader, name string) (migration.VMRun, error) {
	h, err := localRecovery(reader)
	if err != nil {
		return migration.VMRun{}, err
	}
	return h.stopped(ctx, name, migration.VMRun{})
}

// ConfirmStopped rechecks the reviewed attempt, including a final check
// while new launches are excluded. It never clears an admitted attempt
// unless a matching kernel process exit was independently recorded.
func ConfirmStopped(ctx context.Context, reader DomainReader, name string, reviewed migration.VMRun) error {
	if reviewed == (migration.VMRun{}) {
		return ErrObservation
	}
	h, err := localRecovery(reader)
	if err != nil {
		return err
	}
	_, err = h.stopped(ctx, name, reviewed)
	return err
}

func (h recoveryHost) stopped(ctx context.Context, name string, reviewed migration.VMRun) (migration.VMRun, error) {
	if ctx.Err() != nil || !vmName.MatchString(name) {
		return migration.VMRun{}, ErrObservation
	}
	scope, err := h.host.scope()
	if err != nil {
		return migration.VMRun{}, ErrObservation
	}
	defer scope.close()
	g, guard, err := scope.approved(name)
	if err != nil {
		return migration.VMRun{}, ErrObservation
	}
	run, err := guard.StoppedCandidate()
	if err != nil || reviewed != (migration.VMRun{}) && run != reviewed {
		return migration.VMRun{}, ErrObservation
	}
	a := g.Approval
	check := func(r migration.VMRun) error {
		if r != run || !h.absent(name) || ctx.Err() != nil {
			return ErrObservation
		}
		state, e := h.reader.ObserveVM(ctx, name, a.UUID, false)
		if e != nil {
			return ErrObservation
		}
		d, e := state.VerifiedDefinition(a, scope.set.gid, false)
		if e != nil {
			return ErrObservation
		}
		now, e := h.host.inspect(d, a)
		if e != nil || g.Registration.Check(now) != nil || scope.recheck() != nil || !h.absent(name) || ctx.Err() != nil {
			return ErrObservation
		}
		return nil
	}
	if check(run) != nil {
		return migration.VMRun{}, ErrObservation
	}
	if reviewed == (migration.VMRun{}) {
		if fresh, e := guard.StoppedCandidate(); e != nil || fresh != run {
			return migration.VMRun{}, ErrObservation
		}
		return run, nil
	}
	if guard.FinishRun(reviewed, check) != nil {
		return migration.VMRun{}, ErrObservation
	}
	return run, nil
}
