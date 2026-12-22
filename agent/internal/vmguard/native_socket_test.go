package vmguard

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func dataListener(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	must(t, err)
	t.Cleanup(func() { l.Close() })
	must(t, l.SetDeadline(time.Now().Add(5*time.Second)))
	return l
}

func dataSockets(t *testing.T, path string) (server, client *net.UnixConn) {
	t.Helper()
	l := dataListener(t, path)
	client, err := net.DialUnix("unix", nil, l.Addr().(*net.UnixAddr))
	must(t, err)
	t.Cleanup(func() { client.Close() })
	server, err = l.AcceptUnix()
	must(t, err)
	t.Cleanup(func() { server.Close() })
	return server, client
}

func nativeTestPeer(t *testing.T, pid int) nativePeer {
	t.Helper()
	handle, err := openLifetime(pid)
	must(t, err)
	t.Cleanup(handle.close)
	return nativePeer{pid, uint32(os.Geteuid()), uint32(os.Getegid()), handle}
}

func TestNativePeerChecksBothDirections(t *testing.T) {
	path, err := filepath.Abs(filepath.Join(testutil.TempDir(t), "state"))
	must(t, err)
	server, client := dataSockets(t, path)
	valid := nativeTestPeer(t, os.Getpid())
	for source, s := range map[bool]*net.UnixConn{true: server, false: client} {
		must(t, valid.verify(s, path, source))
		for _, bad := range []string{"", "state", path + ".disk", filepath.Dir(path) + "/./state"} {
			if valid.verify(s, bad, source) == nil {
				t.Fatal("wrong purpose or path")
			}
		}
		if valid.verify(s, path, !source) == nil {
			t.Fatal("wrong direction")
		}
		for _, change := range []func(*nativePeer){
			func(p *nativePeer) { p.pid++ }, func(p *nativePeer) { p.uid++ }, func(p *nativePeer) { p.gid++ }, func(p *nativePeer) { p.handle = lifetime{} },
		} {
			bad := valid
			change(&bad)
			if bad.verify(s, path, source) == nil {
				t.Fatal("substituted peer")
			}
		}
	}
	fd, err := server.SyscallConn()
	must(t, err)
	must(t, fd.Control(func(n uintptr) {
		var st unix.Stat_t
		if unix.Fstat(int(n), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
			t.Error("lost original socket")
		}
	}))
	must(t, server.Close())
	if valid.verify(server, path, true) == nil || valid.verify(nil, path, true) == nil {
		t.Fatal("missing connection")
	}
}

func TestNativePeerChildExit(t *testing.T) {
	// Run only this same test in the child with a clean environment.
	// Leave one byte queued on its connected socket before exiting.
	if os.Getenv("NC_TEST_VM_PEER") == "1" {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: os.Getenv("NC_TEST_VM_SOCKET"), Net: "unix"})
		must(t, err)
		defer c.Close()
		_, err = c.Write([]byte{1})
		must(t, err)
		_, err = io.Copy(io.Discard, os.Stdin)
		must(t, err)
		return
	}
	path, err := filepath.Abs(filepath.Join(testutil.TempDir(t), "disk"))
	must(t, err)
	l := dataListener(t, path)
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.Command(exe, "-test.run=^TestNativePeerChildExit$")
	cmd.Env = []string{"NC_TEST_VM_PEER=1", "NC_TEST_VM_SOCKET=" + path, "NODECONTROL_LAN=off", "GORACE=atexit_sleep_ms=0"}
	release, err := cmd.StdinPipe()
	must(t, err)
	must(t, cmd.Start())
	t.Cleanup(func() {
		release.Close()
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
	})
	server, err := l.AcceptUnix()
	must(t, err)
	defer server.Close()
	p := nativeTestPeer(t, cmd.Process.Pid)
	must(t, p.verify(server, path, true))
	if nativeTestPeer(t, os.Getpid()).verify(server, path, true) == nil {
		t.Fatal("accepted listener as client")
	}
	must(t, release.Close())
	must(t, cmd.Wait())
	if p.verify(server, path, true) == nil {
		t.Fatal("retained data accepted as a living peer")
	}
	// Even a live replacement handle must not turn old credentials
	// into evidence. Check the socket's own process reference too.
	p.handle = nativeTestPeer(t, os.Getpid()).handle
	if p.verify(server, path, true) == nil {
		t.Fatal("the stale socket accepted an unrelated live process")
	}
	var b [1]byte
	_, err = io.ReadFull(server, b[:])
	must(t, err)
	if b[0] != 1 {
		t.Fatal("lost queued byte")
	}
}
