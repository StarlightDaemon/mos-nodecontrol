package control

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// A dashboard needs only an independently reviewed reference, not paths,
// disk checksums or VM keys. Both participants must resolve the same
// reference locally. These fields never confer approval on their own.
type StoppedPlan struct {
	Request, Source, Destination, Reference string
}

func StoppedPlanFor(o vmguard.StoppedOrder) StoppedPlan {
	g := o.Offer.Grant
	return StoppedPlan{o.Request, g.Source, g.Destination, o.Reference()}
}

type StoppedConfirmation struct {
	plan          StoppedPlan
	session       uint64
	administrator string
	links         [2]federation.LinkAccess
	tickets       [2]string
	until         time.Time
	used          *atomic.Bool
}

func (StoppedConfirmation) String() string     { return "[private VM confirmation]" }
func (c StoppedConfirmation) GoString() string { return c.String() }

// A task ID means that this endpoint accepted a task. It is never proof
// of completion or authority to start either copy.
type StoppedTasks struct {
	Source, Destination string
}

var ErrVMSubmission = errors.New("VM submission is unconfirmed. Check both task histories before taking further action")

func (s *Service) vmDashboard(ctx context.Context, plan StoppedPlan) (string, [2]federation.LinkAccess, error) {
	var links [2]federation.LinkAccess
	if s.Write == nil || s.Config == nil || s.NodeID == nil || s.ready() != nil ||
		ctx.Value(callerAccessKey{}) != nil || !id(plan.Request) || !id(plan.Source) || !id(plan.Destination) ||
		plan.Source == plan.Destination || !hexID.MatchString(plan.Reference) {
		return "", links, tasks.ErrVMTask
	}
	proof, err := s.Write.AdministratorProof(ctx, plan.Request)
	if err != nil {
		return "", links, tasks.ErrVMTask
	}
	for i, node := range []string{plan.Destination, plan.Source} {
		if node == s.NodeID() {
			continue
		}
		// The endpoint decides which incoming permissions are required.
		// Checking the local link pins the same partner through confirmation.
		link, err := federation.AccessFor(s.Config.StateDir, node)
		if err != nil || link.Review == "" {
			return "", links, tasks.ErrVMTask
		}
		links[i] = link
	}
	return proof, links, nil
}

func (s *Service) vmCall(ctx context.Context, node string, m vmOrderMessage) (vmOrderReply, error) {
	if !m.valid() || ctx.Err() != nil {
		return vmOrderReply{}, tasks.ErrVMTask
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var r vmOrderReply
	var err error
	if node == s.NodeID() {
		r, err = s.vmOrder(ctx, node, m)
	} else {
		err = s.rpc(ctx, node, "vm-order", m, &r)
	}
	// A network error or an unverified refusal cannot decide the result.
	// Never return arbitrary strings from the network to a task or browser.
	if err != nil || !r.matches(m) || ctx.Err() != nil {
		return vmOrderReply{}, tasks.ErrVMTask
	}
	return r, nil
}

func (s *Service) vmCurrent(ctx context.Context, c StoppedConfirmation) bool {
	if s.Write == nil || c.session == 0 || c.session != s.Write.AccessRevision() || !time.Now().Before(c.until) {
		return false
	}
	principal, links, err := s.vmDashboard(ctx, c.plan)
	return err == nil && links == c.links && principal == c.administrator && c.session == s.Write.AccessRevision() && time.Now().Before(c.until)
}

// ReviewStoppedPlan is local to the initiating dashboard. There is no
// forwarding between peers. A review may only be confirmed once.
func (s *Service) ReviewStoppedPlan(ctx context.Context, p StoppedPlan) (StoppedConfirmation, error) {
	var none StoppedConfirmation
	if s.Write == nil {
		return none, tasks.ErrVMTask
	}
	session := s.Write.AccessRevision()
	principal, links, err := s.vmDashboard(ctx, p)
	if err != nil || session == 0 || s.Write.AccessRevision() != session {
		return none, tasks.ErrVMTask
	}
	c := StoppedConfirmation{plan: p, session: session, administrator: principal, links: links, until: time.Now().Add(reviewLifetime), used: new(atomic.Bool)}
	for i, node := range []string{p.Destination, p.Source} {
		r, err := s.vmCall(ctx, node, vmOrderMessage{1, "review", p.Request, p.Reference, ""})
		if err != nil || !s.vmCurrent(ctx, c) {
			return none, tasks.ErrVMTask
		}
		c.tickets[i] = r.Ticket
	}
	return c, nil
}

// ConfirmStoppedPlan rechecks both nodes before submitting either job.
// Submit the receiver first. If its response is lost, no source order is
// issued. Never report an uncertain result as a refusal or retry blindly.
func (s *Service) ConfirmStoppedPlan(ctx context.Context, c StoppedConfirmation) (StoppedTasks, error) {
	var result StoppedTasks
	if c.used == nil || c.used.Swap(true) {
		return result, tasks.ErrVMTask
	}
	p := c.plan
	for _, action := range []string{"check", "confirm"} {
		for i, node := range []string{p.Destination, p.Source} {
			if !s.vmCurrent(ctx, c) {
				if result.Destination != "" {
					return result, ErrVMSubmission
				}
				return result, tasks.ErrVMTask
			}
			r, err := s.vmCall(ctx, node, vmOrderMessage{1, action, p.Request, p.Reference, c.tickets[i]})
			if action == "check" {
				if err != nil {
					return result, tasks.ErrVMTask
				}
				continue
			}
			if err != nil {
				return result, ErrVMSubmission
			}
			if i == 0 {
				result.Destination = r.Task
			} else {
				result.Source = r.Task
			}
		}
	}
	return result, nil
}

// LookupStoppedTasks only reads existing receipts. Missing or unavailable
// evidence leaves the corresponding ID empty. It cannot confirm, resubmit
// or clear a queued job.
func (s *Service) LookupStoppedTasks(ctx context.Context, p StoppedPlan) (StoppedTasks, error) {
	var result StoppedTasks
	principal, links, err := s.vmDashboard(ctx, p)
	if err != nil {
		return result, tasks.ErrVMTask
	}
	for i, node := range []string{p.Destination, p.Source} {
		account, now, err := s.vmDashboard(ctx, p)
		if err != nil || now != links || account != principal {
			return result, ErrVMSubmission
		}
		r, err := s.vmCall(ctx, node, vmOrderMessage{1, "lookup", p.Request, p.Reference, ""})
		if err != nil {
			continue
		}
		if i == 0 {
			result.Destination = r.Task
		} else {
			result.Source = r.Task
		}
	}
	if result.Destination == "" || result.Source == "" {
		return result, ErrVMSubmission
	}
	return result, nil
}
