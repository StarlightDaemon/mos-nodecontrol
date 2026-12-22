package vmguard

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
	"github.com/google/uuid"
)

type copyFixture struct {
	bind    func(context.Context, string, string) error
	release func(context.Context) error
	locked  atomic.Bool
}

func (j *copyFixture) Check() error {
	if j.locked.Load() {
		return ErrObservation
	}
	return nil
}
func (j *copyFixture) Bind(ctx context.Context, s, d string) error { return j.bind(ctx, s, d) }
func (j *copyFixture) Released(ctx context.Context) error          { return j.release(ctx) }

func socketJob(t *testing.T) (socketRoot, LiveEndpoint, vmchannel.DataPaths, *copyFixture) {
	t.Helper()
	r := testSocketRoot(t)
	ep := LiveEndpoint{Approval: migration.LiveApproval{
		Request: uuid.NewString(), Plan: migration.LivePlan{Bytes: 4096},
		Current: func(ctx context.Context, req, actor string, p migration.LivePlan) error { return ctx.Err() },
	}}
	state, a := net.Pipe()
	disk, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close(); state.Close(); disk.Close() })
	w := vmchannel.DataPaths{
		State: vmchannel.DataPath{Wire: state, Limit: 1 << 20},
		Disk:  vmchannel.DataPath{Wire: disk, Limit: 2 << 20},
	}
	return r, ep, w, &copyFixture{bind: func(context.Context, string, string) error { return nil }, release: func(context.Context) error { return nil }}
}

func TestSocketJobRevocationWhileBinding(t *testing.T) {
	r, e, w, job := socketJob(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	job.bind = func(ctx context.Context, s, d string) error {
		job.locked.Store(true)
		<-ctx.Done()
		return ctx.Err()
	}
	err := e.runSockets(ctx, r, true, 61001, 61002, w, job, func() error { return nil }, func(LiveEndpoint, vmchannel.DataPaths) error {
		t.Fatal("transferred despite loss of isolation")
		return nil
	})
	if err == nil || ctx.Err() != nil {
		t.Fatal("pending socket setup retained access until its deadline")
	}
	if st, err := os.Stat(testSocketFolder(t, r, e.Approval.Request)); err != nil || st.Mode().Perm() != 0700 {
		t.Fatal("access was not revoked")
	}
}

func TestSocketJobApprovalAndCleanup(t *testing.T) {
	for _, what := range []string{"success", "locked", "injected", "wrong uid", "denied", "bind failure", "changed during bind", "copy failure", "unreleased", "lost access", "cancelled"} {
		t.Run(what, func(t *testing.T) {
			r, e, w, job := socketJob(t)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			uid := uint32(61001)
			dir := testSocketFolder(t, r, e.Approval.Request)
			switch what {
			case "injected":
				w.Disk.Open = func(context.Context) (*net.UnixConn, error) { t.Fatal("foreign open"); return nil, ErrObservation }
			case "wrong uid":
				uid = r.host.uid
			case "locked":
				job.locked.Store(true)
			}
			var changed atomic.Bool
			bound, transferred, released := false, false, false
			job.bind = func(ctx context.Context, state, disk string) error {
				if state != filepath.Join(dir, "mem") || disk != filepath.Join(dir, "disk") {
					return ErrObservation
				}
				bound = true
				switch what {
				case "bind failure":
					return ErrObservation
				case "changed during bind":
					changed.Store(true)
				case "cancelled":
					cancel()
				}
				return nil
			}
			job.release = func(context.Context) error {
				released = true
				if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
					return ErrObservation
				}
				if what == "unreleased" {
					return ErrObservation
				}
				return nil
			}
			check := func() error {
				if what == "denied" || changed.Load() {
					return ErrObservation
				}
				return nil
			}
			err := e.runSockets(ctx, r, true, uid, 61002, w, job, check, func(ep LiveEndpoint, paths vmchannel.DataPaths) error {
				defer paths.Close()
				transferred = true
				if what == "copy failure" {
					return ErrObservation
				}
				if what == "lost access" {
					job.locked.Store(true)
				}
				a := ep.Approval
				if err := a.Current(ctx, a.Request, a.Initiator, a.Plan); err != nil {
					return err
				}
				for _, path := range []vmchannel.DataPath{paths.State, paths.Disk} {
					if path.Open == nil {
						t.Fatal("missing data path")
					}
				}
				return nil
			})
			success := what == "success"
			skip := what == "locked" || what == "injected" || what == "wrong uid" || what == "denied"
			if (err == nil) != success || bound == skip ||
				transferred != (success || what == "copy failure" || what == "unreleased" || what == "lost access") ||
				released != (success || what == "unreleased") {
				t.Fatal("wrong job result", err, bound, transferred, released)
			}
			st, err := os.Stat(dir)
			if success || skip {
				if !os.IsNotExist(err) {
					t.Fatal("unexpected job directory")
				}
			} else if err != nil || st.Mode().Perm() != 0700 {
				t.Fatal("unsealed job directory")
			}
			for _, c := range []net.Conn{w.State.Wire, w.Disk.Wire} {
				if c.SetDeadline(time.Now()) == nil {
					t.Fatal("leaked connection")
				}
			}
		})
	}
}

func TestSocketJobCancellationRevokesBeforeReturn(t *testing.T) {
	for _, phase := range []string{"initial", "review", "bind"} {
		t.Run(phase, func(t *testing.T) { cancelSocketJob(t, phase) })
	}
}

func cancelSocketJob(t *testing.T, phase string) {
	r, e, w, job := socketJob(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, unblock := make(chan struct{}), make(chan struct{})
	reviewed, bound := false, false
	check := func() error {
		if (!reviewed && phase == "initial") || (reviewed && phase == "review") {
			close(entered)
			<-unblock
		}
		reviewed = true
		return nil
	}
	job.bind = func(ctx context.Context, s, d string) error {
		bound = true
		if phase == "review" {
			return ErrObservation
		}
		close(entered)
		<-ctx.Done()
		<-unblock
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		done <- e.runSockets(ctx, r, true, 61001, 61002, w, job, check, func(LiveEndpoint, vmchannel.DataPaths) error { return ErrObservation })
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		close(unblock)
		<-done
		t.Fatal("setup never started")
	}
	cancel()
	dir := testSocketFolder(t, r, e.Approval.Request)
	if phase == "initial" {
		close(unblock)
		err := <-done
		_, statErr := os.Lstat(dir)
		if err == nil || !os.IsNotExist(statErr) || bound {
			t.Fatal("cancelled initial review left a directory or ran a bind")
		}
		return
	}
	sealed := false
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		if st, err := os.Stat(dir); err == nil && st.Mode().Perm() == 0700 {
			sealed = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(unblock)
	if <-done == nil || !sealed || bound != (phase == "bind") {
		t.Fatal("cancelled setup kept its access or ran a late bind")
	}
}
