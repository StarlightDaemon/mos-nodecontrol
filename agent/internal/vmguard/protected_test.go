package vmguard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Keep the actual directories, ACLs, opened file descriptors and mount ID.
// Only the immutable bit is simulated. These tests set no inode flags.
func protectFixture(t *testing.T, f fixture) fixture {
	t.Helper()
	if f.s.uid == 0 || f.s.gid == 0 {
		t.Skip("uses an unprivileged synthetic pool owner")
	}
	top := filepath.Join(f.a.Pool, "data")
	must(t, unix.Setxattr(top, access, aclBytes(f.a.RuntimeUID, true), 0))
	f.s.immutable = func(fd int) bool {
		var s unix.Stat_t
		if unix.Fstat(fd, &s) != nil || s.Mode&unix.S_IFMT != unix.S_IFDIR {
			return false
		}
		path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		return err == nil && path == top
	}
	p := ProtectedRoot{name: "data", uid: f.s.uid, gid: f.s.gid}
	var err error
	f.a.Protected, err = f.s.protectedRoot(f.a.Pool, p, f.a.RuntimeUID)
	must(t, err)
	return f
}

func TestSelectedPoolConditions(t *testing.T) {
	f := newFixture(t)
	if required, err := f.s.needsProtection(f.a.Pool, 610, 611); err != nil || required {
		t.Fatal("trusted root refused")
	}
	other := f.s
	other.uid++
	if f.s.uid != 0 && f.s.gid != 0 {
		if required, err := other.needsProtection(f.a.Pool, f.s.uid, f.s.gid); err != nil || !required {
			t.Fatal("missed untrusted parent")
		}
	}
	if _, err := other.needsProtection(f.a.Pool, f.s.uid+1, f.s.gid); err != ErrPoolAccess {
		t.Fatal("unexpected owner")
	}
	must(t, os.Chmod(f.a.Pool, 0777))
	if _, err := other.needsProtection(f.a.Pool, f.s.uid, f.s.gid); err != ErrPoolAccess {
		t.Fatal("writable root")
	}
}

func TestProtectedDirectoryNeedsIndependentObservation(t *testing.T) {
	f := protectFixture(t, newFixture(t))
	current := f.read(t)
	p := f.a.Protected
	if len(p.binding()) != 64 || p.folder.Inode == 0 {
		t.Fatal("missing pin")
	}
	raw, err := json.Marshal(p)
	must(t, err)
	if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %+v %#v", p, p, p), p.name) {
		t.Fatal("private folder details")
	}
	bare := p
	bare.seal = [32]byte{}
	bare.folder = object{}
	actual := f.s
	actual.immutable = nil
	if got, err := actual.protectedRoot(f.a.Pool, bare, f.a.RuntimeUID); err == nil || got != (ProtectedRoot{}) {
		t.Fatal("ordinary directory passed the real check")
	}
	if got, err := f.d.inspect(f.a, actual); err == nil || got != (Registration{}) {
		t.Fatal("used a stale flag")
	}
	if immutableDirectory(-1) {
		t.Fatal("bad descriptor")
	}
	q := f.a
	q.Protected = ProtectedRoot{}
	if _, err := f.d.inspect(q, f.s); err != ErrParent {
		t.Fatal("silently changed policy", err)
	}
	q.Protected = bare
	if _, err := f.d.inspect(q, f.s); err == nil {
		t.Fatal("unreviewed protection")
	}
	for _, alter := range []func(*ProtectedRoot){
		func(p *ProtectedRoot) { p.name = "../data" },
		func(p *ProtectedRoot) { p.name = "data/guests" },
		func(p *ProtectedRoot) { p.name = "docker" },
		func(p *ProtectedRoot) { p.uid = 0 },
		func(p *ProtectedRoot) { p.gid = 0 },
		func(p *ProtectedRoot) { p.uid++ },
		func(p *ProtectedRoot) { p.gid++ },
		func(p *ProtectedRoot) { p.uid = f.a.RuntimeUID },
	} {
		bad := bare
		alter(&bad)
		if got, err := f.s.protectedRoot(f.a.Pool, bad, f.a.RuntimeUID); err == nil || got != (ProtectedRoot{}) {
			t.Fatal("unverified owner or directory")
		}
	}
	if _, err := f.s.protectedRoot(f.a.Pool, bare, f.a.RuntimeUID+1); err == nil {
		t.Fatal("wrong runtime")
	}
	must(t, current.Check(f.read(t)))
}

func TestProtectedDirectoryInvalidatesRegistration(t *testing.T) {
	for _, kind := range []string{"unlocked-before", "unlocked-during", "unlocked-after", "replaced", "linked", "pool-writable", "runtime-read", "extra-access", "mount", "different-pool", "folder-alias", "proof", "stale-id", "nested"} {
		t.Run(kind, func(t *testing.T) {
			f := protectFixture(t, newFixture(t))
			f.read(t)
			top := filepath.Join(f.a.Pool, "data")
			switch kind {
			case "unlocked-before", "unlocked-during", "unlocked-after":
				at := map[string]int{"unlocked-before": 1, "unlocked-during": 2, "unlocked-after": 3}[kind]
				n := 0
				f.s.immutable = func(int) bool { n++; return n != at }
			case "replaced", "linked":
				must(t, os.Rename(top, top+".retained"))
				if kind == "linked" {
					must(t, os.Symlink(top+".retained", top))
					break
				}
				must(t, os.Mkdir(top, 0700))
				must(t, unix.Setxattr(top, access, aclBytes(f.a.RuntimeUID, true), 0))
				must(t, os.Rename(filepath.Join(top+".retained", "guests"), filepath.Join(top, "guests")))
			case "pool-writable":
				must(t, os.Chmod(f.a.Pool, 0775))
			case "runtime-read":
				must(t, os.Chmod(top, 0750))
			case "extra-access":
				must(t, unix.Setxattr(top, "user.test", []byte("unexpected"), 0))
			case "mount":
				must(t, os.WriteFile(f.s.mountinfo, []byte(strings.Replace(f.table, "1:1", "1:2", 1)), 0600))
			case "different-pool":
				f.a.Protected = protectFixture(t, newFixture(t)).a.Protected
			case "folder-alias":
				f.a.Protected.name = "other"
			case "proof":
				f.a.Protected.seal[0] ^= 1
			case "stale-id":
				f.a.Protected.folder.Inode++
			case "nested":
				f.a.RelativeDisk = "above/" + f.a.RelativeDisk
				f.d.disk = filepath.Join(f.a.Pool, f.a.RelativeDisk)
			}
			if got, err := f.d.inspect(f.a, f.s); err == nil || got != (Registration{}) {
				t.Fatal("changed folder accepted")
			}
		})
	}
}

func TestProtectedRootOnBothSidesOfTransfer(t *testing.T) {
	p := pairOn(t, protectFixture(t, newFixture(t)), protectFixture(t, newFixture(t)))
	offer, b := p.seal(t)
	x := staging{p, p.vacantSlot(t), offer, b}
	staged := x.verified(t)
	changed := x
	changed.slot.sys.immutable = nil
	if _, err := changed.prepare(t, staged); err == nil {
		t.Fatal("changed destination")
	}
	x.inactive(t)
	ready, err := x.prepare(t, staged)
	must(t, err)
	dst := x.inspectFinal(t, ready)
	changed.src.s.immutable = nil
	if _, err := changed.handover(t.Context(), offer); err == nil {
		t.Fatal("changed source")
	}
	grant, err := x.handover(t.Context(), offer)
	must(t, err)
	finalize := func(s Slot) error {
		return s.AcceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, staged, exclusive{a: x.dst.a}, grant)
	}
	if finalize(changed.slot) == nil {
		t.Fatal("lost receiver protection")
	}
	if _, err := dst.ReserveStart(); err == nil {
		t.Fatal("unverified receiver launched")
	}
	must(t, finalize(x.slot))
	must(t, x.guard.ConfirmActivation(grant))
}
