package vmguard

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

func holdWriting(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	must(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestDestinationLeaseBeforeInstall(t *testing.T) {
	x := newStaging(t)
	r := x.verified(t)
	busy := holdWriting(t, x.path())
	if reg, err := x.prepare(t, r); err == nil || reg != (Registration{}) {
		t.Fatal("installed while busy")
	}
	x.inactive(t)
	if _, err := os.Lstat(filepath.Join(filepath.Dir(x.path()), receiptName(x.offer.Grant))); !os.IsNotExist(err) {
		t.Fatal("published receipt while busy")
	}
	must(t, busy.Close())
	ready, err := x.prepare(t, r)
	must(t, err)
	dst := x.inspectFinal(t, ready)
	if _, err := dst.ReserveStart(); err == nil {
		t.Fatal("busy retry allowed execution")
	}
}

func TestDestinationLeaseRecovery(t *testing.T) {
	for _, step := range []string{"receipt", "rename", "unmark", "acl"} {
		t.Run(step, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			interruptInstall(t, x, r, step)
			path := x.dst.d.disk
			if step == "receipt" {
				path = x.path()
			}
			original, err := os.Stat(path)
			must(t, err)
			busy := holdWriting(t, path)
			if _, _, err := x.recover(t); err == nil {
				t.Fatal("recovered busy file")
			}
			if reg, err := x.prepare(t, r); err == nil || reg != (Registration{}) {
				t.Fatal("continued installation")
			}
			after, err := os.Stat(path)
			must(t, err)
			b, err := os.ReadFile(path)
			must(t, err)
			if !os.SameFile(original, after) || original.Mode() != after.Mode() || !bytes.Equal(b, x.data) {
				t.Fatal("changed busy file")
			}
			if _, err := x.guard.ReserveStart(); err == nil {
				t.Fatal("source unlocked")
			}
			must(t, busy.Close())
			x.slot, r, err = x.recover(t)
			must(t, err)
			ready, err := x.prepare(t, r)
			must(t, err)
			x.inspectFinal(t, ready)
		})
	}
}

func TestDestinationLeaseBetweenInstallSteps(t *testing.T) {
	for _, step := range []string{"place", "unmark", "access"} {
		t.Run(step, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			dir, err := x.slot.holdDirectory()
			must(t, err)
			defer dir.Close()
			loc, err := x.slot.locate(t.Context(), dir, x.offer)
			must(t, err)
			defer loc.close()
			task := installer{ctx: t.Context(), slot: x.slot, staged: r, dir: dir, loc: loc}
			path, stepFn := x.path(), task.place
			if step != "place" {
				must(t, task.place())
				path, stepFn = x.dst.d.disk, task.unmark
			}
			if step == "access" {
				must(t, task.unmark())
				stepFn = task.allowDisk
			}
			requestConflictingWriter(t, path)
			if stepFn() == nil {
				t.Fatal("continued after losing lease")
			}
			info, err := os.Stat(path)
			must(t, err)
			if info.Mode().Perm() != 0600 || task.loc.accessible || task.loc.marked != (step != "access") {
				t.Fatal("unexpected installation state")
			}
		})
	}
}

func TestDestinationLeasePermissionRecheck(t *testing.T) {
	for _, what := range []string{"existing writer", "late open", "name", "receipt", "mode"} {
		t.Run(what, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			ready, err := x.prepare(t, r)
			must(t, err)
			dst := x.inspectFinal(t, ready)
			g, err := x.handover(t.Context(), x.offer)
			must(t, err)
			path := x.dst.d.disk
			receipt := filepath.Join(filepath.Dir(path), receiptName(g))
			var busy *os.File
			if what == "existing writer" {
				busy = holdWriting(t, path)
			}
			checked := false
			err = x.slot.acceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, exclusive{a: x.dst.a}, g, func() error {
				checked = true
				switch what {
				case "late open":
					requestConflictingWriter(t, path)
				case "name":
					must(t, os.Rename(path, path+".former"))
					must(t, os.WriteFile(path, x.data, 0600))
				case "receipt":
					must(t, os.Rename(receipt, receipt+".former"))
				case "mode":
					must(t, os.Chmod(path, 0600))
				}
				return nil
			})
			if err == nil || checked != (busy == nil) {
				t.Fatal("unsafe acceptance")
			}
			if state, _, got, err := x.receiver.Inspect(g.Workload); err != nil || state != "prepared" || got != g {
				t.Fatal("lost prepared state", state, err)
			}
			for _, guard := range []migration.VMGuard{x.guard, dst} {
				if _, err := guard.ReserveStart(); err == nil {
					t.Fatal("accepted new start")
				}
			}
			if busy != nil {
				must(t, busy.Close())
			}
			if what == "late open" || what == "existing writer" {
				must(t, x.slot.AcceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, exclusive{a: x.dst.a}, g))
				run, err := dst.ReserveStart()
				must(t, err)
				must(t, dst.Recheck(run))
				if _, err := x.guard.ReserveStart(); err == nil {
					t.Fatal("source unlocked")
				}
			}
		})
	}
}

func TestDestinationLeaseRejectsRenamedStaging(t *testing.T) {
	for _, op := range []string{"different inode", "link", "missing marker"} {
		t.Run(op, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			dir, err := x.slot.holdDirectory()
			must(t, err)
			defer dir.Close()
			loc, err := x.slot.locate(t.Context(), dir, x.offer)
			must(t, err)
			defer loc.close()
			task := installer{ctx: t.Context(), slot: x.slot, staged: r, dir: dir, loc: loc}
			path := x.path()
			if op == "missing marker" {
				must(t, unix.Fremovexattr(int(loc.file.Fd()), marker))
			} else {
				must(t, os.Rename(path, path+".original"))
				if op == "link" {
					must(t, os.Symlink(path+".original", path))
				} else {
					must(t, os.WriteFile(path, x.data, 0600))
				}
			}
			before, err := os.Lstat(path)
			must(t, err)
			if !loc.current() || task.place() != ErrChanged {
				t.Fatal("accepted substituted staging entry")
			}
			after, err := os.Lstat(path)
			must(t, err)
			if !os.SameFile(before, after) {
				t.Fatal("moved another file")
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(path), receiptName(x.offer.Grant))); !os.IsNotExist(err) {
				t.Fatal("recorded substitute")
			}
			x.inactive(t)
		})
	}
}
