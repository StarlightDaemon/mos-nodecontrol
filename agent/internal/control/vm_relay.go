package control

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// An approved local worker offers ONE direction of a connection. Only
// this order's other endpoint can claim it. Both endpoints do this, so
// the two ordinary signed downloads form a full duplex connection. The
// inner VM protocol authenticates both ends before sending any disk data.
const (
	vmStoppedRelay       = 1
	vmLiveRelay          = 2
	vmJoinTime           = 30 * time.Second
	vmReverseLimit int64 = 1 << 20
	vmWireType           = "application/vnd.mos-nodecontrol.vm-stream"
	vmWirePrefix         = "vm-wire/"
)

type vmRelay struct {
	mu      sync.Mutex
	active  *vmPort
	changed chan struct{}
	waiting map[string]bool
	last    vmClosedRelay
}

// A mismatched signed lookup can reach us just after our own lookup
// failed and removed the port. Remember one closed reference through
// its join deadline. Never retain a ticket, connection or worker.
type vmClosedRelay struct {
	peer, reference string
	version         int
	until           time.Time
}

type vmPort struct {
	version                         int
	enabled                         func() bool
	ctx                             context.Context
	peer, review, reference, ticket string
	until                           time.Time
	out                             net.Conn
	limit                           int64
	matched                         chan struct{}
	claimed                         chan struct{}
}

// Enforce the same ceiling at the sender and receiver. Leave room for
// TLS records, authentication and acknowledgements. The reverse channel
// never carries the guest disk.
func vmBudgets(length int64, source bool) (send, receive int64) {
	if length <= 0 || length > 1<<62 {
		return 0, 0
	}
	forward := length + length/20 + vmReverseLimit
	if source {
		return forward, vmReverseLimit
	}
	return vmReverseLimit, forward
}

func (b *vmRelay) open(p *vmPort) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active != nil || p == nil || (p.version != vmStoppedRelay && p.version != vmLiveRelay) || p.enabled == nil || !p.enabled() || p.ctx.Err() != nil || !time.Now().Before(p.until) {
		return false
	}
	p.ticket = uuid.NewString()
	p.matched = make(chan struct{})
	p.claimed = make(chan struct{})
	b.active = p
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	return true
}

func (b *vmRelay) forget(p *vmPort) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == p {
		b.active = nil
		b.last = vmClosedRelay{p.peer, p.reference, p.version, p.until}
	}
	// A handler which has taken the reader drains the last TLS record.
	select {
	case <-p.claimed:
	default:
		_ = p.out.Close()
	}
}

func (p *vmPort) available(actor, review string) bool {
	if p == nil || p.peer != actor || review == "" || p.review != review || p.ctx.Err() != nil || !time.Now().Before(p.until) || p.enabled == nil || !p.enabled() {
		return false
	}
	select {
	case <-p.claimed:
		return false
	default:
		return true
	}
}

// Either worker can arrive first. A signed lookup can wait briefly for
// the matching worker, but cannot create one or consume a connection.
func (b *vmRelay) ready(ctx context.Context, actor, review, ref string, version int) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == nil {
		if last := b.last; last.peer == actor && last.reference == ref && last.version != version && time.Now().Before(last.until) {
			return "", tasks.ErrVMTask
		}
		if b.waiting[actor] || len(b.waiting) >= 4 {
			return "", tasks.ErrVMTask
		}
		if b.waiting == nil {
			b.waiting = make(map[string]bool)
		}
		b.waiting[actor] = true
		if b.changed == nil {
			b.changed = make(chan struct{})
		}
		notify := b.changed
		b.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-notify:
		}
		b.mu.Lock()
		delete(b.waiting, actor)
	}
	p := b.active
	if ctx.Err() != nil || !p.available(actor, review) || p.reference != ref || p.version != version {
		return "", tasks.ErrVMTask
	}
	select {
	case <-p.matched:
	default:
		close(p.matched)
	}
	return p.ticket, nil
}

func (b *vmRelay) take(actor, review, ticket string) *vmPort {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.active
	if !p.available(actor, review) || p.ticket != ticket {
		return nil
	}
	select {
	case <-p.matched:
	default:
		return nil
	}
	close(p.claimed)
	return p
}

// Separate pipe halves keep a peer finishing its last write from closing
// the other direction prematurely. No application data is buffered here.
type vmDuplex struct {
	net.Conn
	write     net.Conn
	closeOnce sync.Once
	release   func()
}

func (c *vmDuplex) Write(buf []byte) (int, error)      { return c.write.Write(buf) }
func (c *vmDuplex) SetWriteDeadline(t time.Time) error { return c.write.SetWriteDeadline(t) }
func (c *vmDuplex) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}
func (c *vmDuplex) Close() error {
	c.closeOnce.Do(func() {
		_ = c.write.Close()
		_ = c.Conn.Close()
		c.release()
	})
	return nil
}
