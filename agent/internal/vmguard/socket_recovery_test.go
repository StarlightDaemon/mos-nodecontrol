package vmguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func socketCurrent() error { return nil }

func interruptedRequest(id string, source bool) socketRequest {
	return socketRequest{request: id, plan: migration.LivePlan{Bytes: 4096, Epoch: 2}, uid: 61001, gid: 61002, source: source}
}

// Run an actual worker with no native driver. Only the parent holds the
// test directory for cleanup. The process exits with its directory locked,
// bypassing close, listener cleanup and revocation.
func TestSocketWorkerExit(t *testing.T) {
	if id := os.Getenv("NC_TEST_SOCKET_CHILD"); id != "" {
		base, err := os.Getwd()
		must(t, err)
		r := socketRoot{localSystem{uid: uint32(os.Geteuid()), gid: uint32(os.Getegid())}, base}
		q := interruptedRequest(id, os.Getenv("NC_TEST_SOURCE") == "true")
		p, err := r.prepare(q)
		must(t, err)
		defer p.close(nil)
		if !p.bindingOK() {
			t.Fatal("bad initial access")
		}
		_, err = io.WriteString(os.Stdout, "held\n")
		must(t, err)
		var b [1]byte
		_, err = io.ReadFull(os.Stdin, b[:])
		must(t, err)
		if b[0] != 42 {
			t.Fatal("bad handshake")
		}
		os.Exit(23)
	}
	for _, source := range []bool{true, false} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			r := testSocketRoot(t)
			q := interruptedRequest(uuid.NewString(), source)
			dir := testSocketFolder(t, r, q.request)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			exe, err := os.Executable()
			must(t, err)
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSocketWorkerExit$")
			cmd.Dir = r.base
			cmd.Env = []string{"NODECONTROL_LAN=off", "GORACE=atexit_sleep_ms=0", "NC_TEST_SOCKET_CHILD=" + q.request, fmt.Sprintf("NC_TEST_SOURCE=%t", source)}
			in, err := cmd.StdinPipe()
			must(t, err)
			out, err := cmd.StdoutPipe()
			must(t, err)
			must(t, cmd.Start())
			defer func() {
				in.Close()
				if cmd.ProcessState == nil {
					cancel()
					cmd.Wait()
				}
			}()
			var token [5]byte
			_, err = io.ReadFull(out, token[:])
			if err != nil || string(token[:]) != "held\n" {
				t.Fatal("worker did not enter bind")
			}
			if r.revokeInterrupted(q, socketCurrent) == nil {
				t.Fatal("interfered with active worker")
			}
			_, err = in.Write([]byte{42})
			must(t, err)
			var exit *exec.ExitError
			if !errors.As(cmd.Wait(), &exit) || exit.ExitCode() != 23 {
				t.Fatal("wrong worker exit")
			}
			if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != os.FileMode(0700|q.access()<<3) {
				t.Fatal("expected abandoned grant")
			}
			if !source {
				must(t, os.WriteFile(filepath.Join(dir, "partial"), []byte("keep"), 0600))
				must(t, os.Symlink("../unknown", filepath.Join(dir, "disk")))
			}
			for i := 0; i < 2; i++ {
				must(t, r.revokeInterrupted(q, socketCurrent))
				if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
					t.Fatal("permissions still open")
				}
				if n, err := unix.Listxattr(dir, nil); err != nil || n != 0 {
					t.Fatal("stale access entry")
				}
				if _, err := os.Stat(dir + ".hold"); err != nil {
					t.Fatal("record missing")
				}
				if p, err := r.prepare(q); err == nil || p != nil {
					t.Fatal("reused abandoned request")
				}
				if source {
					for _, name := range []string{"mem", "disk"} {
						if st, err := os.Lstat(filepath.Join(dir, name)); err != nil || st.Mode()&os.ModeSocket == 0 {
							t.Fatal("removed stale socket")
						}
					}
				} else {
					if b, err := os.ReadFile(filepath.Join(dir, "partial")); err != nil || string(b) != "keep" {
						t.Fatal("changed other entry")
					}
					if link, err := os.Readlink(filepath.Join(dir, "disk")); err != nil || link != "../unknown" {
						t.Fatal("changed symlink")
					}
				}
			}
		})
	}
}

// Leave the exact receiver grant for inspection, with no listener or
// other process to clean up. This includes the interrupted chmod stage.
func abandonReceiver(t *testing.T) (socketRoot, socketRequest, string) {
	t.Helper()
	r := testSocketRoot(t)
	q := interruptedRequest(uuid.NewString(), false)
	p, err := r.prepare(q)
	must(t, err)
	p.dir.release()
	return r, q, testSocketFolder(t, r, q.request)
}

func TestSocketInterruptedMask(t *testing.T) {
	r, q, dir := abandonReceiver(t)
	must(t, os.Chmod(dir, 0700))
	if n, err := unix.Listxattr(dir, nil); err != nil || n == 0 {
		t.Fatal("missing masked grant")
	}
	must(t, r.revokeInterrupted(q, socketCurrent))
	if n, err := unix.Listxattr(dir, nil); err != nil || n != 0 {
		t.Fatal("retained masked grant")
	}
	d, err := r.lock(q, false)
	must(t, err)
	defer d.release()
	if d.grant(q.access()) == nil || d.recheck(0) != nil {
		t.Fatal("recovery reopened access")
	}
}

func TestSocketInterruptedCatalog(t *testing.T) {
	checkInterruptedCatalog(t, true)
}

func TestSocketInterruptedServiceCatalog(t *testing.T) {
	checkInterruptedCatalog(t, false)
}

// Exercise the catalog on a pool owned by the service as well as a pool
// that requires an independently protected directory. Only the latter
// fixture requires an unprivileged synthetic pool owner.
func checkInterruptedCatalog(t *testing.T, protected bool) {
	t.Helper()
	b := newBoot(t, protected)
	must(t, b.host.publish(b.set))
	must(t, b.call("prepare"))
	must(t, b.call("start"))
	before, err := b.guard.Outstanding()
	must(t, err)
	r := testSocketRoot(t)
	ep := LiveEndpoint{Name: b.g.Approval.Name, Approval: migration.LiveApproval{Request: uuid.NewString(), Plan: migration.LivePlan{
		Workload: b.g.Workload, Bytes: b.g.Approval.Bytes, Epoch: 2, Transaction: uuid.NewString(),
	}}}
	q := ep.socketRequest(b.g.Approval.RuntimeUID, b.set.gid, false)
	p, err := r.prepare(q)
	must(t, err)
	p.dir.release()
	dir := testSocketFolder(t, r, q.request)
	raw, err := os.ReadFile(dir + ".hold")
	must(t, err)
	if len(raw) != 32 || bytes.Contains(raw, []byte(ep.Name)) || bytes.Contains(raw, []byte(q.plan.Workload)) ||
		bytes.Contains([]byte(fmt.Sprintf("%v %#v", q, q)), []byte(q.plan.Workload)) {
		t.Fatal("unexpected record")
	}
	for _, change := range []string{"name", "workload", "size", "review", "epoch", "transaction", "role", "catalog"} {
		other := ep
		host := b.host
		switch change {
		case "name":
			other.Name = "absent"
		case "workload":
			other.Approval.Plan.Workload = uuid.NewString()
		case "size":
			other.Approval.Plan.Bytes += 512
		case "review":
			other.Approval.Plan.Review[0]++
		case "epoch":
			other.Approval.Plan.Epoch++
		case "transaction":
			other.Approval.Plan.Transaction = uuid.NewString()
		case "catalog":
			host.boot = uuid.NewString()
		}
		if other.revokeInterrupted(host, r.base, change == "role") == nil {
			t.Fatal("accepted", change)
		}
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0730 {
			t.Fatal("changed access for", change)
		}
	}
	must(t, ep.revokeInterrupted(b.host, r.base, false))
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
		t.Fatal("catalog recovery failed")
	}
	if after, err := b.guard.Outstanding(); err != nil || after != before || b.call("prepare") == nil {
		t.Fatal("recovery changed ownership")
	}
}

func TestSocketInterruptedRefusesSubstitution(t *testing.T) {
	for _, what := range []string{"request", "uid", "gid", "changed role", "missing", "short", "data", "identity", "link", "extra link", "fifo", "permissions", "xattr", "directory", "root", "other ACL", "different mask", "hidden ACL", "mode", "extra attribute", "changed catalog", "during recheck", "during grant check"} {
		t.Run(what, func(t *testing.T) {
			r, q, dir := abandonReceiver(t)
			record := dir + ".hold"
			now := socketCurrent
			switch what {
			case "request":
				q.request = uuid.NewString()
			case "uid":
				q.uid++
			case "gid":
				q.gid++
			case "changed role":
				q.source = true
			case "short":
				must(t, os.Truncate(record, 8))
			case "data":
				must(t, os.WriteFile(record, make([]byte, 32), 0600))
			case "missing", "identity", "link", "fifo":
				must(t, os.Rename(record, record+".prior"))
				switch what {
				case "identity":
					raw, err := os.ReadFile(record + ".prior")
					must(t, err)
					must(t, os.WriteFile(record, raw, 0600))
				case "link":
					must(t, os.Symlink(record+".prior", record))
				case "fifo":
					must(t, unix.Mkfifo(record, 0600))
				}
			case "extra link":
				must(t, os.Link(record, record+".second"))
			case "permissions":
				must(t, os.Chmod(record, 0644))
			case "xattr":
				must(t, unix.Setxattr(record, "user.test", []byte("unknown"), 0))
			case "directory":
				must(t, os.Rename(dir, dir+".prior"))
				must(t, os.Mkdir(dir, 0700))
				acl := namedAccess(q.uid, 7, 3)
				must(t, unix.Setxattr(dir, accessKey, acl[:], unix.XATTR_CREATE))
			case "root":
				must(t, os.Rename(r.base, r.base+".prior"))
				t.Cleanup(func() { must(t, os.Remove(r.base)); must(t, os.Rename(r.base+".prior", r.base)) })
				must(t, os.Mkdir(r.base, 0711))
				must(t, os.Chmod(r.base, 0711))
				// Both children are original but the service root changed.
				for _, name := range []string{record, dir} {
					old := filepath.Join(r.base+".prior", filepath.Base(name))
					must(t, os.Rename(old, name))
					t.Cleanup(func() { must(t, os.Rename(name, old)) })
				}
			case "other ACL", "different mask", "hidden ACL":
				acl := namedAccess(q.uid+1, 7, 3)
				if what == "different mask" {
					acl = maskedAccess(q.uid, 7, 3, 1)
				}
				if what == "hidden ACL" {
					acl = maskedAccess(q.uid, 7, 1, 0)
				}
				must(t, unix.Setxattr(dir, accessKey, acl[:], unix.XATTR_REPLACE))
			case "mode":
				must(t, os.Chmod(dir, 0731))
			case "extra attribute":
				must(t, unix.Setxattr(dir, "user.test", []byte("unknown"), 0))
			case "changed catalog":
				now = func() error { return ErrObservation }
			case "during recheck":
				now = func() error { return os.Rename(record, record+".old") }
			case "during grant check":
				now = func() error {
					must(t, os.Rename(dir, dir+".old"))
					return os.Mkdir(dir, 0700)
				}
			}
			original, err := os.Open(dir)
			must(t, err)
			defer original.Close()
			before, err := original.Stat()
			must(t, err)
			readACL := func() []byte {
				var acl [44]byte
				n, err := unix.Fgetxattr(int(original.Fd()), accessKey, acl[:])
				must(t, err)
				return acl[:n]
			}
			acl := readACL()
			if r.revokeInterrupted(q, now) != ErrObservation {
				t.Fatal("invalid revocation accepted")
			}
			after, err := original.Stat()
			must(t, err)
			if after.Mode() != before.Mode() || !bytes.Equal(acl, readACL()) {
				t.Fatal("changed unverified grant")
			}
		})
	}
}

func TestSocketRecordExcludesReuseAndCleanup(t *testing.T) {
	r, q, dir := abandonReceiver(t)
	must(t, os.Rename(dir, dir+".moved"))
	if p, err := r.prepare(q); err == nil || p != nil {
		t.Fatal("reused request after rename")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("created replacement")
	}
	for _, duringRelease := range []bool{false, true} {
		p, _ := testSockets(t, true)
		name := filepath.Join(p.dir.root.base, p.dir.recordName())
		change := func() { must(t, os.Rename(name, name+".moved")) }
		if !duringRelease {
			change()
			if p.bindingOK() || p.current() == nil {
				t.Fatal("continued without original record")
			}
		}
		called := false
		if p.close(func() error { called = true; change(); return nil }) == nil || called != duringRelease {
			t.Fatal("removed unverified pair")
		}
		for _, s := range []string{"mem", "disk"} {
			if _, err := os.Lstat(p.dir.path(s)); err != nil {
				t.Fatal("deleted retained socket")
			}
		}
		if st, err := os.Stat(filepath.Dir(p.dir.path("disk"))); err != nil || st.Mode().Perm() != 0700 {
			t.Fatal("owner did not revoke pinned grant")
		}
	}
}
