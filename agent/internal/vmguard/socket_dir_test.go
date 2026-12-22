package vmguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func testSocketRoot(t *testing.T) socketRoot {
	t.Helper()
	dir, err := filepath.Abs(testutil.TempDir(t))
	must(t, err)
	must(t, os.Chmod(dir, 0711))
	return socketRoot{localSystem{uid: uint32(os.Geteuid()), gid: uint32(os.Getegid())}, dir}
}

func TestSocketDirectoryExclusion(t *testing.T) {
	for _, access := range []uint16{1, 3} {
		r := testSocketRoot(t)
		id := uuid.NewString()
		d, err := r.create(id, 61001, 61002)
		must(t, err)
		defer d.release()
		if again, err := r.create(id, 61001, 61002); err == nil || again != nil {
			t.Fatal("reused directory")
		}
		must(t, d.grant(access))
		must(t, d.recheck(access))
		if d.recheck(0) == nil || d.grant(access) == nil {
			t.Fatal("re-granted open directory")
		}
		must(t, d.revoke())
		must(t, d.recheck(0))
		must(t, d.grant(access))
		dir := filepath.Join(r.base, id)
		must(t, os.Rename(dir, dir+".away"))
		must(t, os.Mkdir(dir, 0700))
		if d.recheck(access) == nil || d.revoke() == nil {
			t.Fatal("substitution accepted")
		}
		if o, err := identify(int(d.dir.Fd()), true, 0); err != nil || !privateObject(d.dir, o, r.host, 0700) {
			t.Fatal("original remained accessible")
		}
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
			t.Fatal("replacement changed")
		}
	}
}

func TestSocketDirectoryChecksNamesAndType(t *testing.T) {
	r := testSocketRoot(t)
	d, err := r.create(uuid.NewString(), 61001, 61002)
	must(t, err)
	defer d.release()
	if d.pairOnly() {
		t.Fatal("empty pair")
	}
	listener := dataListener(t, d.path("state"))
	listener.SetUnlinkOnClose(false)
	acl := namedAccess(d.uid, 6, 2)
	must(t, unix.Lsetxattr(d.file("state"), accessKey, acl[:], unix.XATTR_CREATE))
	s, err := d.socket("state", true)
	must(t, err)
	if s.Mode != 0620 {
		t.Fatal("unexpected socket mode")
	}
	must(t, os.Symlink(d.path("state"), d.path("disk")))
	if _, err := d.socket("disk", true); err == nil {
		t.Fatal("accepted socket link")
	}
	if _, err := d.socket("state", false); err == nil {
		t.Fatal("wrong owner")
	}
	must(t, os.WriteFile(d.path("other"), nil, 0600))
	if d.pairOnly() {
		t.Fatal("accepted extra entry")
	}
}
