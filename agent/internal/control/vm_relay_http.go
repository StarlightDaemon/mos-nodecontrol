package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

type vmHello struct {
	Version   int    `json:"version"`
	Reference string `json:"reference"`
	Ticket    string `json:"ticket,omitempty"`
}

func (s *Service) vmConnector() func(context.Context, vmguard.StoppedOrder) (net.Conn, error) {
	p := s.StoppedVM
	if p == nil {
		return nil
	}
	if !p.Relay {
		return p.Connect
	}
	if p.Connect != nil || s.Network == nil && s.Federation == nil {
		return nil
	}
	return s.joinVM
}

func (s *Service) vmRelayPeer(actor, path string, body []byte, w http.ResponseWriter, r *http.Request) {
	if s.vmConnector() == nil || !s.StoppedVM.Relay || actor == s.NodeID() || r.Header.Get(SignatureHeader) == "" ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.Context().Err() != nil {
		http.NotFound(w, r)
		return
	}
	review := callerReview(r.Context())
	if path == "vm-ready" {
		var m vmHello
		if r.Method != http.MethodPost || len(body) > 160 || json.Unmarshal(body, &m) != nil ||
			m.Version != 1 || !hexID.MatchString(m.Reference) || m.Ticket != "" {
			write(w, nil, tasks.ErrVMTask)
			return
		}
		canonical, _ := json.Marshal(m)
		if !bytes.Equal(body, canonical) {
			write(w, nil, tasks.ErrVMTask)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), vmJoinTime)
		defer cancel()
		ticket, err := s.vmWire.ready(ctx, actor, review, m.Reference)
		if err != nil || s.checkAccess(ctx, actor, path) != nil || ctx.Err() != nil {
			write(w, nil, tasks.ErrVMTask)
			return
		}
		m.Ticket = ticket
		write(w, m, nil)
		return
	}

	ticket, ok := strings.CutPrefix(path, vmWirePrefix)
	if !ok || r.Method != http.MethodGet || !id(ticket) || len(body) != 0 || r.Header.Get("Range") != "" {
		http.NotFound(w, r)
		return
	}
	port := s.vmWire.take(actor, review, ticket)
	if port == nil {
		http.NotFound(w, r)
		return
	}
	port.serve(w, r)
}

// GET responses have no outer control signature. Carry opaque TLS records
// only. Never report a successful GET as a completed VM move.
func (p *vmPort) serve(w http.ResponseWriter, r *http.Request) {
	defer p.out.Close()
	stop := context.AfterFunc(r.Context(), func() { _ = p.out.Close() })
	defer stop()
	ctrl := http.NewResponseController(w)
	deadline, ok := p.ctx.Deadline()
	// A stalled proxy cannot leave response writers behind for hours.
	// Between writes the local disk check may legitimately take longer.
	boundWrite := func() error {
		end := time.Now().Add(30 * time.Second)
		if deadline.Before(end) {
			end = deadline
		}
		return ctrl.SetWriteDeadline(end)
	}
	if !ok || boundWrite() != nil {
		http.Error(w, "stream unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", vmWireType)
	w.Header().Set("Cache-Control", "no-store")
	if ctrl.Flush() != nil || ctrl.SetWriteDeadline(time.Time{}) != nil {
		return
	}
	buf := make([]byte, 32<<10)
	for left := p.limit; left > 0; {
		n, err := p.out.Read(buf[:min(int64(len(buf)), left)])
		if n > 0 {
			// Flush even a small control record before awaiting its reply.
			if boundWrite() != nil {
				return
			}
			if wrote, e := w.Write(buf[:n]); e != nil || wrote != n || ctrl.Flush() != nil {
				return
			}
			if ctrl.SetWriteDeadline(time.Time{}) != nil {
				return
			}
			left -= int64(n)
		}
		if err != nil {
			return
		}
	}
}

func (s *Service) vmDownload(ctx context.Context, peer, ticket string, limit int64) (io.ReadCloser, error) {
	client, base, err := s.client(peer)
	if err != nil || client == nil || !id(ticket) {
		return nil, tasks.ErrVMTask
	}
	path := vmWirePrefix + ticket
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, tasks.ErrVMTask
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-store")
	if _, err := s.signRequest(req, peer, path, nil); err != nil {
		return nil, tasks.ErrVMTask
	}
	fetch := *client
	fetch.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := fetch.Do(req)
	if err != nil {
		return nil, tasks.ErrVMTask
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != vmWireType ||
		resp.Header.Get("Content-Encoding") != "" || resp.Uncompressed || resp.ContentLength > limit || resp.ContentLength == 0 {
		_ = resp.Body.Close()
		return nil, tasks.ErrVMTask
	}
	return resp.Body, nil
}

func (s *Service) joinVM(parent context.Context, o vmguard.StoppedOrder) (net.Conn, error) {
	g := o.Offer.Grant
	send, receive := vmBudgets(o.Offer.Manifest.Length, s.NodeID() == g.Source)
	return s.openVMStream(parent, g.Source, g.Destination, o.Reference(), send, receive)
}

func (s *Service) openVMStream(parent context.Context, source, destination, reference string, send, receive int64) (net.Conn, error) {
	self, peer := s.NodeID(), destination
	if self == destination {
		peer = source
	}
	deadline, ok := parent.Deadline()
	if !ok || parent.Err() != nil || send <= 0 || receive <= 0 || !hexID.MatchString(reference) ||
		!id(peer) || !id(self) || peer == self || self != source && self != destination {
		return nil, tasks.ErrVMTask
	}
	a, err := s.requireAccess(peer, "workload")
	if err != nil || a.Review == "" {
		return nil, tasks.ErrVMTask
	}
	ctx, cancel := context.WithCancel(parent)
	out, writer := net.Pipe()
	p := &vmPort{ctx: ctx, peer: peer, review: a.Review, reference: reference,
		until: time.Now().Add(vmJoinTime), out: out, limit: send}
	if deadline.Before(p.until) {
		p.until = deadline
	}
	if !s.vmWire.open(p) {
		cancel()
		out.Close()
		writer.Close()
		return nil, tasks.ErrVMTask
	}
	in, feed := net.Pipe()
	conn := &vmDuplex{Conn: in, write: writer, release: func() {
		cancel()
		s.vmWire.forget(p)
		feed.Close()
	}}
	// The join clock stops once both HTTP requests have connected. The
	// worker deadline and cancellation still apply throughout the stream.
	timer := time.AfterFunc(time.Until(p.until), cancel)
	defer timer.Stop()
	joined := false
	defer func() {
		if !joined {
			conn.Close()
		}
	}()
	var answer vmHello
	if s.rpc(ctx, peer, "vm-ready", vmHello{Version: 1, Reference: p.reference}, &answer) != nil ||
		answer.Version != 1 || answer.Reference != p.reference || !id(answer.Ticket) {
		return nil, tasks.ErrVMTask
	}
	// Do not begin the download until the other worker has also found
	// this port. Otherwise a rejected GET can remove this port before
	// the peer's lookup arrives, stranding it in a new wait.
	select {
	case <-ctx.Done():
		return nil, tasks.ErrVMTask
	case <-p.matched:
	}
	body, err := s.vmDownload(ctx, peer, answer.Ticket, receive)
	if err != nil {
		return nil, tasks.ErrVMTask
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer body.Close()
		defer feed.Close()
		_, _ = io.CopyN(feed, body, receive)
	}()
	select {
	case <-ctx.Done():
		return nil, tasks.ErrVMTask
	case <-ended:
		return nil, tasks.ErrVMTask
	case <-p.claimed:
	}
	current, err := s.requireAccess(peer, "workload")
	if !timer.Stop() || err != nil || current != a || ctx.Err() != nil || !time.Now().Before(p.until) {
		return nil, tasks.ErrVMTask
	}
	joined = true
	return conn, nil
}
