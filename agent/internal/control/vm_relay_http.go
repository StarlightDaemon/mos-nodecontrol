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

const vmHelloLimit = 160

type vmHello struct {
	Version   int    `json:"version"`
	Reference string `json:"reference"`
	Ticket    string `json:"ticket,omitempty"`
}

// The signed answer has one canonical message and the same version
// and reference as the request. Never release a ticket from a second
// object, a duplicate field or an unrequested protocol revision.
func decodeVMReady(body []byte, in, out any) error {
	want, ok := in.(vmHello)
	dst, valid := out.(*vmHello)
	if !ok || !valid || dst == nil || len(body) > vmHelloLimit ||
		(want.Version != vmStoppedRelay && want.Version != vmLiveRelay) || !hexID.MatchString(want.Reference) || want.Ticket != "" {
		return tasks.ErrVMTask
	}
	var got vmHello
	if json.Unmarshal(body, &got) != nil || got.Version != want.Version || got.Reference != want.Reference || !id(got.Ticket) {
		return tasks.ErrVMTask
	}
	canonical, _ := json.Marshal(got)
	if !bytes.Equal(body, canonical) && !bytes.Equal(body, append(canonical, '\n')) {
		return tasks.ErrVMTask
	}
	*dst = got
	return nil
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

func (s *Service) relayEnabled(version int) bool {
	switch version {
	case vmStoppedRelay:
		return s.StoppedVM != nil && s.StoppedVM.Relay && s.vmConnector() != nil
	case vmLiveRelay:
		return s.liveVM != nil && s.liveVM.relay && (s.Network != nil || s.Federation != nil)
	default:
		return false
	}
}

func (s *Service) vmRelayPeer(actor, path string, body []byte, w http.ResponseWriter, r *http.Request) {
	if (!s.relayEnabled(vmStoppedRelay) && !s.relayEnabled(vmLiveRelay)) || actor == s.NodeID() || r.Header.Get(SignatureHeader) == "" ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.Context().Err() != nil {
		http.NotFound(w, r)
		return
	}
	review := callerReview(r.Context())
	if path == "vm-ready" {
		var m vmHello
		if r.Method != http.MethodPost || len(body) > vmHelloLimit || json.Unmarshal(body, &m) != nil ||
			!s.relayEnabled(m.Version) || !hexID.MatchString(m.Reference) || m.Ticket != "" {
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
		ticket, err := s.vmWire.ready(ctx, actor, review, m.Reference, m.Version)
		if err != nil || !s.relayEnabled(m.Version) || s.checkAccess(ctx, actor, path) != nil || ctx.Err() != nil {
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
	return s.openRelay(parent, source, destination, reference, send, receive, vmStoppedRelay)
}

// A live review or reply carries only control records. Never use this
// small symmetric allowance to transport memory, devices or disks.
func (s *Service) openLiveVMStream(parent context.Context, source, destination, reference string) (net.Conn, error) {
	if !localLive(parent) {
		return nil, tasks.ErrLiveVM
	}
	conn, err := s.openRelay(parent, source, destination, reference, vmProposalLimit, vmProposalLimit, vmLiveRelay)
	if err != nil {
		return nil, tasks.ErrLiveVM
	}
	return conn, nil
}

func (s *Service) openRelay(parent context.Context, source, destination, reference string, send, receive int64, version int) (net.Conn, error) {
	if !s.relayEnabled(version) || s.NodeID == nil {
		return nil, tasks.ErrVMTask
	}
	live, stopped := s.liveVM, s.StoppedVM
	enabled := func() bool {
		return s.relayEnabled(version) && (version == vmLiveRelay && s.liveVM == live || version == vmStoppedRelay && s.StoppedVM == stopped)
	}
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
	p := &vmPort{ctx: ctx, peer: peer, review: a.Review, reference: reference, version: version, enabled: enabled,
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
	if s.rpc(ctx, peer, "vm-ready", vmHello{Version: version, Reference: p.reference}, &answer) != nil ||
		answer.Version != version || answer.Reference != p.reference || !id(answer.Ticket) || !enabled() {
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
	if !timer.Stop() || err != nil || current != a || ctx.Err() != nil || !time.Now().Before(p.until) || !enabled() {
		return nil, tasks.ErrVMTask
	}
	joined = true
	return conn, nil
}
