package vmguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func runningXML() string {
	return strings.NewReplacer(
		`<console type="pty">`, `<console type="pty" tty="/dev/pts/7"><source path="/dev/pts/7"/>`,
		`<serial type="pty">`, `<serial type="pty"><source path="/dev/pts/7"/>`,
	).Replace(callbackXML(true))
}

func TestActiveXMLNotAcceptedAtRegistrationOrLaunch(t *testing.T) {
	raw := runningXML()
	d, err := observedDefinition(raw, "7", 61001, 61002)
	if err != nil || d != parsed(t, layout) {
		t.Fatal("terminal normalization", err)
	}
	if _, err := Parse(raw); err == nil {
		t.Fatal("runtime XML accepted as inactive")
	}
	if _, _, err := parseLaunch(raw, true, 61001, 61002); err == nil {
		t.Fatal("active tty supplied before launch")
	}
	for _, edit := range [][2]string{
		{`tty="/dev/pts/7"`, `tty="/dev/pts/8"`}, {"/dev/pts/7", "/dev/tty"}, {"/dev/pts/7", "/dev/pts/07"},
		{vmLabels, ""}, {"+61001", "+61002"}, {`id="7"`, `id="8"`}, {`path="/dev/pts/7"`, `path="/dev/pts/7" mode="bind"`},
		{"</serial>", `<source path="/dev/pts/7"/></serial>`}, {"</devices>", nic + "</devices>"},
	} {
		bad := strings.Replace(raw, edit[0], edit[1], 1)
		if _, err := observedDefinition(bad, "7", 61001, 61002); err == nil || bad == raw {
			t.Fatal(edit[0])
		}
	}
}

type queryFunc func(context.Context, string, string, bool) (LocalState, error)

func (q queryFunc) ObserveVM(ctx context.Context, n, id string, running bool) (LocalState, error) {
	return q(ctx, n, id, running)
}

type observationCase struct {
	b       *bootFixture
	h       recoveryHost
	child   *exec.Cmd
	release *os.File
	off     bool
}

func newObservation(t *testing.T) *observationCase {
	t.Helper()
	return observeBoot(t, newBoot(t, false))
}

func observeBoot(t *testing.T, b *bootFixture) *observationCase {
	t.Helper()
	must(t, b.host.publish(b.set))
	must(t, b.call("prepare"))
	must(t, b.call("start"))
	input, release, err := os.Pipe()
	must(t, err)
	cmd := exec.Command("/bin/sh", "-c", "read -r word || exit 0")
	cmd.Stdin = input
	must(t, cmd.Start())
	t.Cleanup(func() { release.Close(); input.Close(); cmd.Wait() })
	x := &observationCase{b: b, child: cmd, release: release}
	bind := func(raw string) string {
		return strings.ReplaceAll(strings.Replace(raw, "/tank/guests/", "/tank/data/guests/", 1), "+61001:", fmt.Sprintf("+%d:", b.g.Approval.RuntimeUID))
	}
	x.h = recoveryHost{
		host: b.host, daemon: b.host.caller,
		reader: queryFunc(func(_ context.Context, name, id string, running bool) (LocalState, error) {
			if name != b.g.Approval.Name || id != b.g.Approval.UUID || running == x.off {
				return LocalState{}, ErrObservation
			}
			if running {
				return LocalState{Instance: "7", Inactive: bind(layout), Active: bind(runningXML())}, nil
			}
			return LocalState{Instance: "-", Inactive: bind(layout)}, nil
		}),
		pid:    func(string) (int, error) { return cmd.Process.Pid, nil },
		absent: func(string) bool { return x.off },
		identity: func(pid int, uid, gid uint32) (uint64, error) {
			if pid != cmd.Process.Pid || uid != b.g.Approval.RuntimeUID || gid != 61002 {
				return 0, ErrObservation
			}
			return 3, nil
		},
		running: func(d Definition, a Approval, gid uint32, pid int) (Registration, error) {
			if d.digest != b.f.d.digest || a != b.g.Approval || pid != cmd.Process.Pid || gid != 61002 {
				return Registration{}, ErrObservation
			}
			return b.g.Registration, nil
		},
	}
	return x
}
func (x *observationCase) exit(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must(t, x.h.watchWith(ctx, "orbit", func(handle lifetime, ctx context.Context) error {
		if !handle.alive() {
			t.Fatal("process already gone")
		}
		must(t, x.release.Close())
		return handle.wait(ctx)
	}))
	x.off = true
}
func (x *observationCase) review(t *testing.T) migration.VMRun {
	t.Helper()
	r, err := x.h.stopped(t.Context(), "orbit", migration.VMRun{})
	must(t, err)
	if r == (migration.VMRun{}) {
		t.Fatal("empty stop proof")
	}
	return r
}

func TestRecoveryProcessAndIndependentStop(t *testing.T) {
	x := newObservation(t)
	b := x.b
	run, err := b.guard.Outstanding()
	must(t, err)
	if err := x.h.watchWith(t.Context(), "orbit", func(lifetime, context.Context) error { return nil }); err == nil {
		t.Fatal("early wakeup counted as an exit")
	}
	fail := errors.New("cancelled")
	if err := x.h.watchWith(t.Context(), "orbit", func(lifetime, context.Context) error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	x.off = true
	if _, err := x.h.stopped(t.Context(), "orbit", run); err == nil || b.call("prepare") == nil {
		t.Fatal("absent process cleared a hold")
	}
	x.off = false
	x.exit(t)
	if b.call("prepare") == nil {
		t.Fatal("process exit allowed a start")
	}
	reviewed := x.review(t)
	if reviewed.Attempt != run.Attempt || reviewed.Revision == run.Revision {
		t.Fatal("stale review")
	}
	if _, err := x.h.stopped(t.Context(), "orbit", run); err == nil {
		t.Fatal("stale confirmation")
	}
	if _, err := x.h.stopped(t.Context(), "orbit", reviewed); err != nil {
		t.Fatal(err)
	}
	must(t, b.call("prepare"))
	if _, err := x.h.stopped(t.Context(), "orbit", reviewed); err == nil {
		t.Fatal("old review cleared a different attempt")
	}
	must(t, b.call("start"))
}

func TestRecoveryRechecksCurrentGuestAndDiskUnderLock(t *testing.T) {
	for _, label := range []string{"disk", "process", "guest", "approval", "vault", "race"} {
		t.Run(label, func(t *testing.T) {
			x := newObservation(t)
			x.exit(t)
			run := x.review(t)
			read := x.h.reader
			n := 0
			x.h.reader = queryFunc(func(ctx context.Context, name, id string, running bool) (LocalState, error) {
				n++
				data, err := read.ObserveVM(ctx, name, id, running)
				if n == 2 {
					switch label {
					case "disk":
						must(t, os.Rename(x.b.f.d.disk, x.b.f.d.disk+".old"))
						rawFile(t, x.b.f.d.disk, x.b.f.a)
					case "process":
						x.off = false
					case "guest":
						data.Inactive = strings.ReplaceAll(data.Inactive, "131072", "262144")
					case "approval":
						must(t, os.Rename(x.b.file(), x.b.file()+".old"))
					case "vault":
						must(t, os.Rename(x.b.l.Dir, x.b.l.Dir+".old"))
					case "race":
						if x.b.call("prepare") == nil {
							t.Fatal("concurrent launch")
						}
						return LocalState{}, ErrObservation
					}
				}
				return data, err
			})
			if _, err := x.h.stopped(t.Context(), "orbit", run); err == nil || n != 2 {
				t.Fatal("missing final recheck", n)
			}
			if label != "vault" {
				if held, err := x.b.guard.Outstanding(); err != nil || held != run {
					t.Fatal("lost reservation")
				}
			}
		})
	}
}

func TestRecoveryRejectsChangedRunningIdentity(t *testing.T) {
	for _, label := range []string{"disk", "pid", "lifespan", "daemon", "active", "inactive", "catalog"} {
		t.Run(label, func(t *testing.T) {
			x := newObservation(t)
			read := x.h.reader
			n := 0
			x.h.reader = queryFunc(func(ctx context.Context, name, id string, running bool) (LocalState, error) {
				n++
				data, err := read.ObserveVM(ctx, name, id, running)
				if n == 2 {
					switch label {
					case "disk":
						x.b.g.Registration = Registration{}
					case "daemon":
						x.b.process.Since++
					case "active":
						data.Active = strings.ReplaceAll(data.Active, "131072", "262144")
					case "inactive":
						data.Inactive = strings.ReplaceAll(data.Inactive, "131072", "262144")
					case "catalog":
						must(t, os.Rename(x.b.file(), x.b.file()+".old"))
					}
				}
				return data, err
			})
			// Modify the backing facts of closures, not the copied host value.
			origPID, origID := x.h.pid, x.h.identity
			x.h.pid = func(name string) (int, error) {
				if label == "pid" && n == 2 {
					return 0, ErrObservation
				}
				return origPID(name)
			}
			x.h.identity = func(p int, u, g uint32) (uint64, error) {
				if label == "lifespan" && n == 2 {
					return 55, nil
				}
				return origID(p, u, g)
			}
			if err := x.h.watchWith(t.Context(), "orbit", func(lifetime, context.Context) error { t.Fatal("accepted changed identity"); return nil }); err == nil || n != 2 {
				t.Fatal("unverified watch", n)
			}
		})
	}
}
