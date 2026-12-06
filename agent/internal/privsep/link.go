// Package privsep splits the agent into a root main process and an
// unprivileged network process (docs/PRIVSEP.md).
//
// link.go is the channel between them: a Unix socket pair created before the
// network process starts. There is no socket file. Each logical connection is
// a fresh socket pair whose one end is handed across as a file descriptor, so
// both sides can run ordinary net/http over it.
package privsep

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"
)

// Link is one end of a channel. One side only dials, the other only accepts.
type Link struct {
	conn *net.UnixConn
	mu   sync.Mutex // one descriptor message at a time
	once sync.Once
	done chan struct{}
}

// NewPair creates a channel and returns its two ends as files, ready to be
// inherited by a child process. Both are close-on-exec until passed on.
func NewPair() (dialer, acceptor *os.File, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), "privsep-dial"), os.NewFile(uintptr(fds[1]), "privsep-accept"), nil
}

// NewLink wraps one end of a channel. It takes over f.
func NewLink(f *os.File) (*Link, error) {
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	u, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("privsep: not a Unix socket")
	}
	return &Link{conn: u, done: make(chan struct{})}, nil
}

// Dial opens a new connection to the other side.
func (l *Link) Dial(ctx context.Context) (net.Conn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "privsep-conn"), os.NewFile(uintptr(fds[1]), "privsep-conn")
	defer theirs.Close()
	defer mine.Close()
	l.mu.Lock()
	_ = l.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if deadline, ok := ctx.Deadline(); ok {
		_ = l.conn.SetWriteDeadline(deadline)
	}
	_, _, err = l.conn.WriteMsgUnix([]byte{1}, syscall.UnixRights(int(theirs.Fd())), nil)
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return net.FileConn(mine)
}

// Accept waits for the other side to dial. It fails for good once the other
// side has gone away, which is how each process notices the other's death.
func (l *Link) Accept() (net.Conn, error) {
	buf, oob := make([]byte, 1), make([]byte, syscall.CmsgSpace(4))
	for {
		n, oobn, _, _, err := l.conn.ReadMsgUnix(buf, oob)
		if err != nil {
			l.shut()
			return nil, err
		}
		if n == 0 && oobn == 0 {
			l.shut()
			return nil, net.ErrClosed
		}
		messages, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			continue
		}
		var conn net.Conn
		for _, m := range messages {
			fds, err := syscall.ParseUnixRights(&m)
			if err != nil {
				continue
			}
			for _, fd := range fds {
				syscall.CloseOnExec(fd)
				f := os.NewFile(uintptr(fd), "privsep-conn")
				if conn == nil {
					conn, _ = net.FileConn(f)
				}
				f.Close()
			}
		}
		if conn != nil {
			return conn, nil
		}
	}
}

func (l *Link) shut() { l.once.Do(func() { close(l.done) }) }

// Close closes this end; the other side's Accept or Dial then fails.
func (l *Link) Close() error {
	l.shut()
	return l.conn.Close()
}

// Done is closed when the link is closed or the other side is gone (the
// latter is noticed by Accept, so only the accepting end learns of it).
func (l *Link) Done() <-chan struct{} { return l.done }

// Addr makes Link a net.Listener.
func (l *Link) Addr() net.Addr { return linkAddr{} }

type linkAddr struct{}

func (linkAddr) Network() string { return "privsep" }
func (linkAddr) String() string  { return "privsep" }

// Client returns an HTTP client whose every connection is dialled over the
// link. The host in request URLs is ignored.
func (l *Link) Client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return l.Dial(ctx) },
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 0,
		DisableCompression:    true,
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
