package vmchannel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"sync"
	"time"
)

// DataPath has a dedicated encrypted peer connection and a local Unix
// endpoint. Open must honor cancellation, verify the precise native
// process and purpose, and transfer ownership of the descriptor. The peer
// cannot select a path. Never supply a libvirt management connection.
type DataPath struct {
	Wire  net.Conn                                     `json:"-"`
	Open  func(context.Context) (*net.UnixConn, error) `json:"-"`
	Limit uint64                                       `json:"-"` // per direction, independently approved
}

// An explicit end in each direction allows a native half-close without
// treating a truncated TLS connection as a complete transfer.
func (p DataPath) bridge(ctx context.Context, c *tls.Conn, source bool, check func() error) error {
	local, err := p.Open(ctx)
	if local == nil {
		return errChannel
	}
	defer local.Close()
	stop := context.AfterFunc(ctx, func() { _ = local.Close() })
	defer stop()
	deadline, ok := ctx.Deadline()
	if err != nil || !ok || local.SetDeadline(deadline) != nil || check() != nil {
		return errChannel
	}
	results := make(chan error, 2)
	go func() {
		results <- sendFrames(c, local, p.Limit, source, check)
	}()
	go func() {
		err := receiveFrames(local, c, p.Limit, !source, check)
		if err == nil {
			err = local.CloseWrite()
		}
		results <- err
	}()
	if <-results != nil {
		// Release the other direction before joining it, even if both
		// the peer and the native process have stopped responding.
		_ = p.Wire.Close()
		_ = local.Close()
		<-results
		return errChannel
	}
	if <-results != nil || check() != nil {
		return errChannel
	}
	send := func() bool {
		return writeAll(c, []byte{finished}) == nil && c.CloseWrite() == nil
	}
	receive := func() bool {
		b, err := io.ReadAll(io.LimitReader(c, 2))
		return err == nil && len(b) == 1 && b[0] == finished
	}
	if source {
		if !send() || !receive() {
			return errChannel
		}
	} else if !receive() || !send() {
		return errChannel
	}
	return check()
}

func (DataPath) String() string     { return "[private VM data path]" }
func (p DataPath) GoString() string { return p.String() }

func (p DataPath) valid() bool {
	return p.Wire != nil && p.Open != nil && p.Limit > 0 && p.Limit < 1<<53
}

// DataPaths is for a full replica with one disk. Each stream is duplex
// and independently flow controlled. Disk traffic can proceed while the
// native state socket is still waiting for its local connection.
type DataPaths struct{ State, Disk DataPath }

func (p DataPaths) Close() {
	for _, path := range []DataPath{p.State, p.Disk} {
		if path.Wire != nil {
			_ = path.Wire.Close()
		}
	}
}

const (
	dispatch = 1
	admitted = 2
	finished = 3
)

func marker(c *tls.Conn, value byte) bool {
	var b [1]byte
	_, err := io.ReadFull(c, b[:])
	return err == nil && b[0] == value
}

// LiveData consumes both connections. Neither native endpoint is opened
// until the two distinct purposes and the same local order are proven.
// The receiver records its single admission before sending either ack.
func (b Binding) LiveData(ctx context.Context, paths DataPaths, source bool, approval []byte, admit func(context.Context) error) error {
	if !paths.State.valid() || !paths.Disk.valid() || source != (admit == nil) {
		paths.Close()
		return errChannel
	}
	ctx, cancel := context.WithCancel(ctx)
	peer := b.Source
	if source {
		peer = b.Destination
	}
	check := func() error { return b.Check(ctx, peer) }
	// Both paths can block waiting for native work. Revoke idle and
	// backpressured connections even when no further frame arrives.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if check() != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-stopped }()
	ready := make(chan struct{}, 2)
	proceed := make(chan struct{})
	var wg sync.WaitGroup
	worker := func(path DataPath, purpose purpose) {
		defer wg.Done()
		err := b.exchange(ctx, path.Wire, source, purpose, approval, func(c *tls.Conn) error {
			if source {
				if check() != nil || writeAll(c, []byte{dispatch}) != nil || !marker(c, admitted) {
					return errChannel
				}
			} else if !marker(c, dispatch) {
				return errChannel
			}
			ready <- struct{}{}
			select {
			case <-ctx.Done():
				return errChannel
			case <-proceed:
			}
			if check() != nil || (!source && writeAll(c, []byte{admitted}) != nil) {
				return errChannel
			}
			return path.bridge(ctx, c, source, check)
		})
		if err != nil {
			cancel()
		}
	}
	wg.Add(2)
	go worker(paths.State, liveState)
	go worker(paths.Disk, liveDisk)
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			wg.Wait()
			return errChannel
		}
	}
	if check() != nil || (!source && admit(ctx) != nil) || check() != nil {
		cancel()
		wg.Wait()
		return errChannel
	}
	close(proceed)
	wg.Wait()
	if check() != nil {
		return errChannel
	}
	return nil
}
