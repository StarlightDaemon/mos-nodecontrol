package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

// The network helpers see these short signed messages. They do not see
// the disk manifest, guest identity, placements, accounts or permission
// files. A ticket is useful only in a request signed by its original peer.
type vmOrderMessage struct {
	Version   int    `json:"version"`
	Action    string `json:"action"`
	Request   string `json:"request"`
	Reference string `json:"reference"`
	Ticket    string `json:"ticket,omitempty"`
}

type vmOrderReply struct {
	Version   int    `json:"version"`
	Reference string `json:"reference"`
	Ticket    string `json:"ticket,omitempty"`
	Task      string `json:"task,omitempty"`
}

func (m vmOrderMessage) valid() bool {
	if m.Version != 1 || !id(m.Request) || !hexID.MatchString(m.Reference) {
		return false
	}
	switch m.Action {
	case "review", "lookup":
		return m.Ticket == ""
	case "check", "confirm":
		return id(m.Ticket)
	}
	return false
}

func (r vmOrderReply) matches(m vmOrderMessage) bool {
	if r.Version != 1 || r.Reference != m.Reference {
		return false
	}
	switch m.Action {
	case "review":
		return id(r.Ticket) && r.Task == ""
	case "check":
		return r.Ticket == m.Ticket && r.Task == ""
	case "confirm", "lookup":
		return r.Ticket == "" && id(r.Task)
	}
	return false
}

type vmOrderBook struct {
	mu        sync.Mutex
	approvals map[string]vmLocalOrder
}

type vmLocalOrder struct {
	actor, request, reference string
	until                     time.Time
	review                    vmguard.StoppedReview
	checked                   bool
}

// Bound both total memory and a single member's outstanding requests.
// A repeated review does not replace, extend or consume another ticket.
func (b *vmOrderBook) save(actor string, m vmOrderMessage, r vmguard.StoppedReview, now time.Time) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.approvals == nil {
		b.approvals = make(map[string]vmLocalOrder)
	}
	count := 0
	for k, v := range b.approvals {
		if !now.Before(v.until) {
			delete(b.approvals, k)
			continue
		}
		if v.actor != actor {
			continue
		}
		count++
		if v.request == m.Request {
			if v.reference != m.Reference {
				return "", tasks.ErrVMTask
			}
			if !r.SameSession(v.review) {
				delete(b.approvals, k)
				count--
				continue
			}
			return k, nil
		}
	}
	if count >= 8 || len(b.approvals) >= maxReviews {
		return "", tasks.ErrVMTask
	}
	ticket := uuid.NewString()
	b.approvals[ticket] = vmLocalOrder{actor, m.Request, m.Reference, now.Add(reviewLifetime), r, false}
	return ticket, nil
}

func (b *vmOrderBook) find(actor string, m vmOrderMessage, now time.Time) (vmguard.StoppedReview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.approvals[m.Ticket]
	if !ok || actor != r.actor || r.request != m.Request || r.reference != m.Reference {
		return vmguard.StoppedReview{}, tasks.ErrVMTask
	}
	if m.Action == "confirm" || !now.Before(r.until) {
		delete(b.approvals, m.Ticket)
	}
	if !now.Before(r.until) || (m.Action == "confirm" && !r.checked) {
		return vmguard.StoppedReview{}, tasks.ErrVMTask
	}
	return r.review, nil
}

func (b *vmOrderBook) checked(actor string, m vmOrderMessage, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.approvals[m.Ticket]
	if !ok || m.Action != "check" || actor != r.actor || m.Request != r.request || m.Reference != r.reference || !now.Before(r.until) {
		return false
	}
	r.checked = true
	b.approvals[m.Ticket] = r
	return true
}

func (s *Service) vmOrderPeer(actor string, w http.ResponseWriter, r *http.Request) {
	if s.StoppedVM == nil || s.StoppedVM.Resolve == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get(SignatureHeader) == "" || actor == s.NodeID() {
		write(w, nil, tasks.ErrVMTask)
		return
	}
	var m vmOrderMessage
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	if err != nil || len(raw) > 1024 || json.Unmarshal(raw, &m) != nil {
		write(w, nil, tasks.ErrVMTask)
		return
	}
	expected, err := json.Marshal(m)
	if err != nil || !bytes.Equal(expected, raw) {
		write(w, nil, tasks.ErrVMTask)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	reply, err := s.vmOrder(ctx, actor, m)
	write(w, reply, err)
}

func (s *Service) vmOrder(ctx context.Context, actor string, m vmOrderMessage) (vmOrderReply, error) {
	var none vmOrderReply
	if !m.valid() || ctx.Err() != nil || s.StoppedVM == nil || s.StoppedVM.Resolve == nil || !id(actor) {
		return none, tasks.ErrVMTask
	}
	o, err := s.StoppedVM.Resolve(ctx, m.Request)
	if err != nil || o.Initiator != actor || o.Request != m.Request || o.Reference() != m.Reference {
		return none, tasks.ErrVMTask
	}
	reply := vmOrderReply{Version: 1, Reference: m.Reference}
	switch m.Action {
	case "review":
		r, err := s.ReviewStoppedVM(ctx, o)
		if err != nil {
			return none, tasks.ErrVMTask
		}
		reply.Ticket, err = s.vmOrders.save(actor, m, r, time.Now())
		if err != nil {
			return none, tasks.ErrVMTask
		}
	case "check", "confirm":
		r, err := s.vmOrders.find(actor, m, time.Now())
		if err != nil {
			return none, tasks.ErrVMTask
		}
		if m.Action == "check" {
			j, err := s.vmSubmission(ctx, o)
			if err != nil || r.Recheck(ctx, s.vmRequest(j, nil)) != nil {
				return none, tasks.ErrVMTask
			}
			if _, found, err := s.Jobs.FindStoppedVM(ctx, j); err != nil || found {
				return none, tasks.ErrVMTask
			}
			if !s.vmOrders.checked(actor, m, time.Now()) {
				return none, tasks.ErrVMTask
			}
			reply.Ticket = m.Ticket
		} else {
			task, err := s.ConfirmStoppedVM(ctx, o, r)
			if err != nil {
				return none, tasks.ErrVMTask
			}
			reply.Task = task.ID
		}
	case "lookup":
		j, err := s.vmSubmission(ctx, o)
		if err != nil {
			return none, tasks.ErrVMTask
		}
		t, found, err := s.Jobs.FindStoppedVM(ctx, j)
		if err != nil || !found {
			return none, tasks.ErrVMTask
		}
		reply.Task = t.ID
	}
	if !reply.matches(m) {
		return none, tasks.ErrVMTask
	}
	return reply, nil
}
