package vmguard

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRuntimeFileRequiresExactPrivateAccessAndPinnedRegistration(t *testing.T) {
	f := newFixture(t)
	reg := f.read(t)
	a, s := f.a, f.s
	const gid = 61002
	root, _, _, err := s.openPool(a.Pool)
	must(t, err)
	defer root.Close()
	file, o, err := heldChild(int(root.Fd()), a.RelativeDisk, false, a.Bytes)
	must(t, err)
	defer file.Close()
	// Use the actual access list with simulated runtime ownership. Tests
	// have no authority to change file owners or launch a hypervisor.
	live := o
	live.UID, live.GID = a.RuntimeUID, gid
	if !liveAccess(file, live, a.RuntimeUID, gid) || liveAccess(file, o, a.RuntimeUID, gid) ||
		liveAccess(file, live, a.RuntimeUID+1, gid) || liveAccess(file, live, a.RuntimeUID, gid+1) {
		t.Fatal("runtime identity")
	}
	for _, mode := range []uint16{0666, 0640, 0670, 04660} {
		changed := live
		changed.Mode = mode
		if liveAccess(file, changed, a.RuntimeUID, gid) {
			t.Fatal("mode mismatch")
		}
	}
	normalized := live
	normalized.UID, normalized.GID = s.uid, s.gid
	now, err := s.inspectPath(f.d, a, true, nil, &normalized)
	must(t, err)
	must(t, reg.Check(now))
	normalized.Inode++
	replaced, err := s.inspectPath(f.d, a, true, nil, &normalized)
	must(t, err)
	if reg.Check(replaced) == nil {
		t.Fatal("replacement produced the original registration")
	}
	if _, err := s.runningFile(f.d, a, gid, os.Getpid()); err == nil {
		t.Fatal("stopped ownership accepted during execution")
	}
	must(t, unix.Fsetxattr(int(file.Fd()), access, aclBytes(a.RuntimeUID+1, false), 0))
	if liveAccess(file, live, a.RuntimeUID, gid) {
		t.Fatal("wrong named runtime user")
	}
	must(t, unix.Fremovexattr(int(file.Fd()), access))
	if liveAccess(file, live, a.RuntimeUID, gid) {
		t.Fatal("missing access list")
	}
}
