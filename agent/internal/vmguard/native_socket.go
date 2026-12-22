package vmguard

import (
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// nativePeer describes the independently observed QEMU, never a process
// selected by a network request. The original kernel handle stays open.
type nativePeer struct {
	pid      int
	uid, gid uint32
	handle   lifetime
}

func (nativePeer) String() string     { return "[private VM socket peer]" }
func (p nativePeer) GoString() string { return p.String() }

// Check the connected socket itself. The sending QEMU connects to our
// local socket. The receiving QEMU listens on its own socket. The name
// of the other end is not identity evidence. A management proxy, passed
// listener created by another process or missing kernel proof must fail.
func (p nativePeer) verify(c *net.UnixConn, path string, source bool) error {
	if c == nil || p.pid <= 1 || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || len(path) > 107 || !p.handle.alive() {
		return ErrObservation
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return ErrObservation
	}
	valid := false
	err = raw.Control(func(descriptor uintptr) {
		fd := int(descriptor)
		kind, e := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
		if e != nil || kind != unix.SOCK_STREAM {
			return
		}
		local, le := unix.Getsockname(fd)
		remote, re := unix.Getpeername(fd)
		server, a := local.(*unix.SockaddrUnix)
		client, b := remote.(*unix.SockaddrUnix)
		if !source {
			server, client = client, server
		}
		if le != nil || re != nil || !a || !b || server.Name != path || (client.Name != "" && client.Name != "@") {
			return
		}
		peer, e := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil || peer == nil || int(peer.Pid) != p.pid || peer.Uid != p.uid || peer.Gid != p.gid {
			return
		}
		// Peer credentials are historical. Require the kernel's own
		// reference to that peer to overlap the pinned process lifetime.
		pidfd, e := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		if e != nil || pidfd < 0 {
			return
		}
		other := lifetime{os.NewFile(uintptr(pidfd), "VM socket peer")}
		defer other.close()
		valid = other.alive() && p.handle.alive()
	})
	if err != nil || !valid {
		return ErrObservation
	}
	return nil
}
