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
	h, err := localRecovery(reader)
	if err != nil {
		return err
	}
	return h.watch(ctx, name)
}

func (h recoveryHost) watch(ctx context.Context, name string) error {
	return h.watchWith(ctx, name, lifetime.wait)
}

func (h recoveryHost) watchWith(ctx context.Context, name string, wait func(lifetime, context.Context) error) error {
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
	check := func() (string, error) {
		state, e := h.reader.ObserveVM(ctx, a.Name, a.UUID, true)
		if e != nil {
			return "", ErrObservation
		}
		d, e := state.VerifiedDefinition(a, gid, true)
		if e != nil {
			return "", ErrObservation
		}
		current, e := h.running(d, a, gid, pid)
		if e != nil || g.Registration.Check(current) != nil {
			return "", ErrObservation
		}
		now, ep := h.pid(name)
		start, ei := h.identity(pid, a.RuntimeUID, gid)
		service, ed := h.daemon()
		if ep != nil || ei != nil || ed != nil || now != pid || start != since || service != daemon || scope.recheck() != nil || !handle.alive() || ctx.Err() != nil {
			return "", ErrObservation
		}
		return state.Instance, nil
	}
	id, err := check()
	if err != nil {
		return ErrObservation
	}
	watch, err := guard.WatchNative(daemon.binding(id, gid))
	if err != nil {
		return ErrObservation
	}
	if again, e := check(); e != nil || again != id {
		return ErrObservation
	}
	if err := wait(handle, ctx); err != nil {
		return err
	}
	if err := watch.RecordExit(func() error {
		if ctx.Err() != nil || scope.recheck() != nil {
			return ErrObservation
		}
		return handle.exited()
	}); err != nil {
		return ErrObservation
	}
	return nil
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
