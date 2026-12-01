package health

import (
	"context"
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// Only a process running as the node's administrative UID may use the
// private command socket. The CLI makes the reciprocal check before writing
// any HTTP headers or request body. Unix socket mode remains a separate gate.
func verifyLocalPeer(conn net.Conn, uid uint32) error {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("administrative connection requires a Unix socket")
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var socketErr error
	err = raw.Control(func(fd uintptr) {
		cred, socketErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil {
		return err
	}
	if socketErr != nil {
		return socketErr
	}
	if cred == nil || cred.Uid != uid {
		return errors.New("administrative socket peer has an unexpected UID")
	}
	return nil
}

func dialLocalPeer(ctx context.Context, path string, uid uint32) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := verifyLocalPeer(conn, uid); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

type localAdminListener struct {
	net.Listener
	uid uint32
}

func (l localAdminListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if verifyLocalPeer(conn, l.uid) == nil {
			return conn, nil
		}
		conn.Close()
	}
}
