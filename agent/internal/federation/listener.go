package federation

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"
	"time"
)

// Listener owns the LAN server. It runs whenever the node has an identity and
// a cluster address, with or without peers: the pairing routes need it. The
// registry is read on every request, so an enrollment change needs no restart.
type Listener struct {
	mu       sync.Mutex
	address  string
	cancel   context.CancelFunc
	done     chan struct{}
	overview *Overview
}

func NewListener(overview *Overview) *Listener { return &Listener{overview: overview} }
func (l *Listener) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stop()
}
func (l *Listener) stop() {
	if l.cancel != nil {
		l.cancel()
		<-l.done
		l.cancel = nil
	}
	l.address = ""
}
func (l *Listener) Reload(ctx context.Context, address string, report func(error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if address != "" && address == l.address && ctx.Err() == nil {
		select {
		case <-l.done:
		default:
			return // already serving this address
		}
	}
	l.stop()
	if address == "" || ctx.Err() != nil {
		return
	}
	l.address = address
	run, cancel := context.WithCancel(ctx)
	l.cancel = cancel
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		wait := time.Second
		for run.Err() == nil {
			err := l.overview.ServePeers(run, address)
			if err == nil {
				return
			}
			report(err)
			var op *net.OpError
			if !errors.As(err, &op) || !errors.Is(op.Err, syscall.EADDRNOTAVAIL) {
				return
			}
			select {
			case <-run.Done():
				return
			case <-time.After(wait):
			}
			wait = min(time.Minute, wait*2)
		}
	}()
}
