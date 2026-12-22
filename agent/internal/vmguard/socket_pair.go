package vmguard

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

type dataSocket struct {
	name     string
	listener *net.UnixListener
	identity object
	used     atomic.Bool
}

type socketPair struct {
	dir    *socketDirectory
	source bool
	ends   [2]dataSocket
	mu     sync.Mutex
	sealed bool
	closed bool
}

func (r socketRoot) prepare(q socketRequest) (*socketPair, error) {
	d, err := r.lock(q, true)
	if err != nil {
		return nil, ErrObservation
	}
	p := &socketPair{dir: d, source: q.source}
	p.ends[0].name, p.ends[1].name = "mem", "disk"
	if q.source {
		// Both listeners stay inaccessible to QEMU until their exact
		// identities and connect-only permissions have been verified.
		for i := range p.ends {
			if p.listen(&p.ends[i]) != nil {
				_ = p.close(nil)
				return nil, ErrObservation
			}
		}
		if p.verifyPair(0) != nil || d.grant(1) != nil || p.verifyPair(1) != nil {
			_ = p.close(nil)
			return nil, ErrObservation
		}
		p.sealed = true
	} else if d.grant(3) != nil {
		_ = p.close(nil)
		return nil, ErrObservation
	}
	return p, nil
}

func (p *socketPair) listen(s *dataSocket) error {
	d := p.dir
	if d.recheck(0) != nil {
		return ErrObservation
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: d.path(s.name)})
	if err != nil {
		return ErrObservation
	}
	l.SetUnlinkOnClose(false)
	s.listener = l
	before, err := d.socket(s.name, true)
	if err != nil {
		return ErrObservation
	}
	acl := namedAccess(d.uid, 6, 2)
	if unix.Lsetxattr(d.file(s.name), accessKey, acl[:], unix.XATTR_CREATE) != nil {
		return ErrObservation
	}
	before.Mode = 0620
	s.identity = before
	return p.verifySocket(s)
}

func (p *socketPair) verifySocket(s *dataSocket) error {
	d := p.dir
	now, err := d.socket(s.name, p.source)
	if err != nil || now != s.identity {
		return ErrObservation
	}
	if p.source {
		var acl [44]byte
		var list [256]byte
		path := d.file(s.name)
		if n, e := unix.Llistxattr(path, list[:]); e != nil || string(list[:n]) != accessKey+"\x00" {
			return ErrObservation
		}
		if n, e := unix.Lgetxattr(path, accessKey, acl[:]); e != nil || n != len(acl) || acl != namedAccess(d.uid, 6, 2) {
			return ErrObservation
		}
	}
	return nil
}

func (p *socketPair) verifyPair(access uint16) error {
	if p.dir.recheck(access) != nil || !p.dir.pairOnly() {
		return ErrObservation
	}
	for i := range p.ends {
		if p.verifySocket(&p.ends[i]) != nil {
			return ErrObservation
		}
	}
	return nil
}

// The native receiver must bind both paths under independently enforced
// process isolation. Freeze the namespace before dialing either one.
func (p *socketPair) seal() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.source || p.sealed {
		return ErrObservation
	}
	unchanged := p.dir.recheck(3) == nil
	if p.dir.revoke() != nil || !unchanged {
		return ErrObservation
	}
	for i := range p.ends {
		end := &p.ends[i]
		o, err := p.dir.socket(end.name, false)
		if err != nil {
			return ErrObservation
		}
		end.identity = o
	}
	if p.verifyPair(0) != nil {
		return ErrObservation
	}
	p.sealed = true
	return nil
}

func (p *socketPair) bindingOK() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	if p.source {
		return p.sealed && p.verifyPair(1) == nil
	}
	return !p.sealed && p.dir.recheck(3) == nil
}

func (p *socketPair) current() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || !p.sealed {
		return ErrObservation
	}
	if p.source {
		return p.verifyPair(1)
	}
	return p.verifyPair(0)
}

func (p *socketPair) open(ctx context.Context, s *dataSocket) (*net.UnixConn, error) {
	end, ok := ctx.Deadline()
	if !s.used.CompareAndSwap(false, true) || !ok || !end.After(time.Now()) || ctx.Err() != nil || p.current() != nil {
		return nil, ErrObservation
	}
	var conn *net.UnixConn
	var err error
	if p.source {
		l := s.listener
		if l.SetDeadline(end) != nil {
			return nil, ErrObservation
		}
		stop := context.AfterFunc(ctx, func() { _ = l.Close() })
		conn, err = l.AcceptUnix()
		stop()
		_ = l.Close()
	} else {
		c, e := new(net.Dialer).DialContext(ctx, "unix", p.dir.path(s.name))
		if e != nil {
			return nil, ErrObservation
		}
		var valid bool
		conn, valid = c.(*net.UnixConn)
		if !valid {
			c.Close()
			return nil, ErrObservation
		}
	}
	if err != nil || ctx.Err() != nil || p.current() != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, ErrObservation
	}
	return conn, nil
}

// Revoke on every exit. Without independent native release evidence
// leave both names and the private request directory for reconciliation.
// Never use recursive cleanup or unlink a replacement on listener close.
func (p *socketPair) close(released func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrObservation
	}
	p.closed = true
	d := p.dir
	defer d.release()
	for i := range p.ends {
		if l := p.ends[i].listener; l != nil {
			_ = l.Close()
		}
	}
	access := uint16(0)
	if p.source {
		access = 1
	} else if !p.sealed {
		access = 3
	}
	matched := d.recheck(access) == nil
	if d.revoke() != nil || !matched {
		return ErrObservation
	}
	if released == nil {
		return nil
	}
	if !p.sealed || p.verifyPair(0) != nil || released() != nil || p.verifyPair(0) != nil {
		return ErrObservation
	}
	for i := range p.ends {
		s := &p.ends[i]
		if d.recheck(0) != nil || p.verifySocket(s) != nil || unix.Unlinkat(int(d.dir.Fd()), s.name, 0) != nil {
			return ErrObservation
		}
	}
	parent := int(d.parent.Fd())
	if d.recheck(0) != nil || unix.Unlinkat(parent, d.folder, unix.AT_REMOVEDIR) != nil ||
		d.parent.Sync() != nil || !d.recordOK() || unix.Unlinkat(parent, d.recordName(), 0) != nil || d.parent.Sync() != nil {
		return ErrObservation
	}
	return nil
}
