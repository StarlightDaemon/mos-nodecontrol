package vmguard

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func aclBytes(uid uint32, dir bool) []byte {
	owner, user := byte(6), byte(6)
	if dir {
		owner, user = 7, 1
	}
	b := []byte{
		2, 0, 0, 0,
		1, 0, owner, 0, 255, 255, 255, 255,
		2, 0, user, 0, 0, 0, 0, 0,
		4, 0, 0, 0, 255, 255, 255, 255,
		16, 0, user, 0, 255, 255, 255, 255,
		32, 0, 0, 0, 255, 255, 255, 255,
	}
	binary.LittleEndian.PutUint32(b[16:], uid)
	return b
}

func TestACLRequiresEveryEntry(t *testing.T) {
	for _, dir := range []bool{true, false} {
		b := aclBytes(61001, dir)
		if !runtimeACL(b, 61001, dir) || runtimeACL(b, 61002, dir) || runtimeACL(b, 61001, !dir) || runtimeACL(b[:43], 61001, dir) || runtimeACL(append(b, 0), 61001, dir) {
			t.Fatal("access list shape")
		}
		for i := range b {
			b[i] ^= 1
			if runtimeACL(b, 61001, dir) {
				t.Fatalf("unverified byte %d", i)
			}
			b[i] ^= 1
		}
	}
}

const access = "system.posix_acl_access"

type fixture struct {
	d     Definition
	a     Approval
	s     localSystem
	table string
}

func rawFile(t *testing.T, path string, a Approval) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	must(t, err)
	must(t, f.Truncate(int64(a.Bytes)))
	must(t, f.Close())
	must(t, unix.Setxattr(path, access, aclBytes(a.RuntimeUID, false), 0))
}

// Use the real mount ID of a private test directory and a synthetic mount
// table. No mounts or accounts are created. The outer directory is 0700.
func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := testutil.TempDir(t)
	must(t, os.Chmod(dir, 0700))
	d := parsed(t, layout)
	a := approved()
	s := localSystem{mountinfo: filepath.Join(dir, "mountinfo"), uid: uint32(os.Geteuid()), gid: uint32(os.Getegid())}
	s.protection = func(context.Context, string, string, *os.File) mos.Protection { return mos.DirectDevice }
	if a.RuntimeUID == s.uid {
		a.RuntimeUID++
	}
	a.Pool = filepath.Join(dir, "tank")
	a.RelativeDisk = "data/" + a.RelativeDisk
	d.disk = filepath.Join(a.Pool, a.RelativeDisk)
	guest := filepath.Dir(d.disk)
	parent := filepath.Dir(guest)
	must(t, os.MkdirAll(guest, 0700))
	for _, path := range []string{a.Pool, filepath.Dir(parent)} {
		must(t, os.Chmod(path, 0755))
	}
	for _, path := range []string{parent, guest} {
		must(t, unix.Setxattr(path, access, aclBytes(a.RuntimeUID, true), 0))
	}
	rawFile(t, d.disk, a)
	var st unix.Statx_t
	must(t, unix.Statx(unix.AT_FDCWD, a.Pool, 0, unix.STATX_MNT_ID, &st))
	table := fmt.Sprintf("%d 1 1:1 / %s rw - ext4 pool rw\n", st.Mnt_id, a.Pool)
	must(t, os.WriteFile(s.mountinfo, []byte(table), 0600))
	return fixture{d, a, s, table}
}

func (f fixture) read(t *testing.T) Registration {
	t.Helper()
	r, err := f.d.inspect(f.a, f.s)
	must(t, err)
	if r == (Registration{}) {
		t.Fatal("empty registration")
	}
	return r
}

func TestRegistrationTracksIdentityAndStartAuthority(t *testing.T) {
	f := newFixture(t)
	r := f.read(t)
	if _, err := f.d.Inspect(f.a); err != ErrRegistration {
		t.Fatal("accepted a test location through the production entry")
	}
	must(t, r.Check(f.read(t)))
	l := migration.Ledger{Dir: filepath.Join(testutil.TempDir(t), "authority"), Node: uuid.NewString()}
	must(t, os.Mkdir(l.Dir, 0700))
	id := uuid.NewString()
	v, err := r.Guard(l, id, f.read(t))
	must(t, err)
	must(t, v.Adopt())
	// A normal fixed-size guest write does not replace the disk.
	h, err := os.OpenFile(f.d.disk, os.O_WRONLY, 0)
	must(t, err)
	_, err = h.WriteAt([]byte{42}, 0)
	must(t, err)
	must(t, h.Close())
	must(t, r.Check(f.read(t)))
	// Rename and replace it with the same size and permissions.
	must(t, os.Rename(f.d.disk, f.d.disk+".old"))
	rawFile(t, f.d.disk, f.a)
	other := f.read(t)
	if r.Check(other) != ErrChanged || (Registration{}).Check(Registration{}) != ErrChanged {
		t.Fatal("registration reuse")
	}
	if _, err := r.Guard(l, id, other); err != ErrChanged {
		t.Fatal("guard on a replacement")
	}
	substitute, err := other.Guard(l, id, other)
	must(t, err)
	if _, err := substitute.ReserveStart(); err == nil {
		t.Fatal("substituted registration authorized")
	}
	must(t, os.Rename(f.d.disk+".old", f.d.disk))
	must(t, r.Check(f.read(t)))
	run, err := v.ReserveStart()
	must(t, err)
	must(t, v.Recheck(run))
}

func TestMountAndLayoutChanges(t *testing.T) {
	f := newFixture(t)
	r := f.read(t)
	for _, change := range [][2]string{{"ext4", "tmpfs"}, {"1:1 / ", "1:1 /other "}, {" rw -", " ro -"}, {"pool rw", "pool ro"}, {f.a.Pool, filepath.Dir(f.a.Pool)}} {
		must(t, os.WriteFile(f.s.mountinfo, []byte(strings.Replace(f.table, change[0], change[1], 1)), 0600))
		if reg, err := f.d.inspect(f.a, f.s); err != ErrRegistration || reg != (Registration{}) {
			t.Fatal("unverified mount")
		}
	}
	must(t, os.WriteFile(f.s.mountinfo, []byte("99"+f.table), 0600))
	if _, err := f.d.inspect(f.a, f.s); err == nil {
		t.Fatal("wrong mount ID")
	}
	must(t, os.WriteFile(f.s.mountinfo, []byte(strings.Replace(f.table, "1:1", "1:2", 1)), 0600))
	if r.Check(f.read(t)) != ErrChanged {
		t.Fatal("changed mount record")
	}
	must(t, os.WriteFile(f.s.mountinfo, []byte(f.table), 0600))
	f.d.digest = parsed(t, strings.Replace(layout, "Sample-v1", "Sample-v2", 1)).digest
	if r.Check(f.read(t)) != ErrChanged {
		t.Fatal("changed definition")
	}
}

func TestDiskAndAncestorRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  error
		alter func(*testing.T, *fixture) error
	}{
		{"pool-ownership", ErrPoolAccess, func(_ *testing.T, f *fixture) error { f.s.uid++; return nil }},
		{"pool-write", ErrPoolAccess, func(_ *testing.T, f *fixture) error { return os.Chmod(f.a.Pool, 0775) }},
		{"ancestor-write", ErrParent, func(_ *testing.T, f *fixture) error { return os.Chmod(filepath.Join(f.a.Pool, "data"), 0777) }},
		{"folder-read", ErrParent, func(_ *testing.T, f *fixture) error { return os.Chmod(filepath.Dir(f.d.disk), 0750) }},
		{"foreign-uid", ErrParent, func(_ *testing.T, f *fixture) error { f.a.RuntimeUID++; return nil }},
		{"missing-acl", ErrRegistration, func(_ *testing.T, f *fixture) error { return unix.Removexattr(f.d.disk, access) }},
		{"extra-xattr", ErrRegistration, func(_ *testing.T, f *fixture) error { return unix.Setxattr(f.d.disk, "user.test", []byte("x"), 0) }},
		{"world-readable", ErrRegistration, func(_ *testing.T, f *fixture) error { return os.Chmod(f.d.disk, 0664) }},
		{"wrong-size", ErrRegistration, func(_ *testing.T, f *fixture) error { f.a.Bytes += 512; return nil }},
		{"hardlink", ErrRegistration, func(_ *testing.T, f *fixture) error { return os.Link(f.d.disk, f.d.disk+".link") }},
		{"symlink", ErrRegistration, func(t *testing.T, f *fixture) error {
			must(t, os.Rename(f.d.disk, f.d.disk+".old"))
			return os.Symlink(f.d.disk+".old", f.d.disk)
		}},
		{"parent-link", ErrRegistration, func(t *testing.T, f *fixture) error {
			dir := filepath.Dir(f.d.disk)
			must(t, os.Rename(dir, dir+".old"))
			return os.Symlink(dir+".old", dir)
		}},
		{"fifo", ErrRegistration, func(t *testing.T, f *fixture) error {
			must(t, os.Rename(f.d.disk, f.d.disk+".old"))
			return unix.Mkfifo(f.d.disk, 0600)
		}},
		{"missing", ErrRegistration, func(_ *testing.T, f *fixture) error { return os.Rename(f.d.disk, f.d.disk+".old") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			must(t, tc.alter(t, &f))
			if reg, err := f.d.inspect(f.a, f.s); err != tc.want || reg != (Registration{}) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}
