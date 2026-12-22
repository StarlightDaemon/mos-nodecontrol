package control

import (
	"context"
	"net"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// StoppedPlatform is installed only when the host has a protected local
// catalog, a real native interlock and a bounded relay. The shipping
// agent installs none. Never accept an address or disk path from the task.
type StoppedPlatform struct {
	catalog *vmguard.StoppedCatalog
	// Check local guest and host compatibility before either participant
	// can confirm readiness. This check does not depend on a disk hash.
	preflight func(context.Context, vmguard.StoppedProposal) error
	// proposal is a local lookup by request and verified MOS account proof.
	// It must check the administrator's approved intent, native eligibility
	// and placement without reentering a ledger. The same intent must stay
	// authorized through confirmation, execution and recovery.
	proposal func(context.Context, string, string, string) (vmguard.StoppedProposal, error)
	// Resolve is a local lookup of a previously agreed order. Never
	// construct a placement or accept a disk offered by the network.
	Resolve func(context.Context, string) (vmguard.StoppedOrder, error)
	Native  vmguard.NativeExclusion
	Current func(context.Context, vmguard.StoppedOrder) error
	Source  func(context.Context, vmguard.StoppedOrder) (vmguard.StoppedSource, error)
	Target  func(context.Context, vmguard.StoppedOrder) (vmguard.StoppedTarget, error)
	// Relay selects the signed, bounded worker connection. Connect is
	// an isolated test transport. Never fall back from one to the other.
	Relay   bool
	Connect func(context.Context, vmguard.StoppedOrder) (net.Conn, error)
}

// NewStoppedPlatform binds the authenticated relay to protected local
// order resolution. The host must independently recheck runtime and
// compatibility under exclusion. No network request can enroll a guest.
func NewStoppedPlatform(c *vmguard.StoppedCatalog, native vmguard.NativeExclusion,
	preflight func(context.Context, vmguard.StoppedProposal) error, compatible func(context.Context, vmguard.StoppedOrder) error) (*StoppedPlatform, error) {
	if c == nil || native == nil || preflight == nil || compatible == nil {
		return nil, tasks.ErrVMTask
	}
	return &StoppedPlatform{
		catalog: c, proposal: c.ApprovedProposal, preflight: preflight,
		Resolve: c.Resolve, Native: native, Source: c.Source, Target: c.Target, Relay: true,
		Current: func(ctx context.Context, o vmguard.StoppedOrder) error {
			if c.Current(ctx, o) != nil || compatible(ctx, o) != nil || ctx.Err() != nil {
				return tasks.ErrVMTask
			}
			return nil
		},
	}, nil
}

func (s *Service) vmAuthority(ctx context.Context, j tasks.StoppedVM) error {
	p := s.StoppedVM
	if ctx.Err() != nil || p == nil || p.Native == nil || p.Current == nil || p.proposal == nil || s.vmConnector() == nil ||
		s.Write == nil || !s.currentWrite(ctx) || s.Jobs == nil || s.NodeID == nil || s.Config == nil || s.ready() != nil || j.Node != s.NodeID() {
		return tasks.ErrVMTask
	}
	g := j.Order.Offer.Grant
	peer := g.Destination
	switch j.Node {
	case g.Source:
		if p.Source == nil {
			return tasks.ErrVMTask
		}
	case g.Destination:
		if active, err := s.maintenance(); err != nil || active || p.Target == nil {
			return tasks.ErrVMTask
		}
		peer = g.Source
	default:
		return tasks.ErrVMTask
	}
	if !id(j.Order.Request) || !id(j.Order.Initiator) || !id(peer) || peer == j.Node ||
		s.checkAccess(ctx, peer, "workload") != nil {
		return tasks.ErrVMTask
	}
	if actor := j.Order.Initiator; actor != j.Node {
		access, err := s.requireAccess(actor, "workload")
		if err != nil || j.AccessReview == "" || j.AccessReview != access.Review {
			return tasks.ErrVMTask
		}
	} else if j.AccessReview != "" {
		return tasks.ErrVMTask
	}
	if p.Current(ctx, j.Order) != nil {
		return tasks.ErrVMTask
	}
	proof, err := s.Write.AdministratorProof(ctx, j.Order.Request)
	if err != nil || proof != j.Principal || !s.currentWrite(ctx) || ctx.Err() != nil {
		return tasks.ErrVMTask
	}
	q, err := p.proposal(ctx, s.Config.StateDir, j.Order.Request, proof)
	g.Digest = ""
	if err != nil || q.Intent != g || !g.ValidVMIntent() || q.Request != j.Order.Request || q.Initiator != j.Order.Initiator ||
		!s.currentWrite(ctx) || ctx.Err() != nil {
		return tasks.ErrVMTask
	}
	return nil
}

// A remote initiator must match the identity and permission revision
// attached by the authenticated request handler. A caller cannot submit
// an order as the local server or nominate another initiating member.
func (s *Service) vmSubmission(ctx context.Context, o vmguard.StoppedOrder) (tasks.StoppedVM, error) {
	if s.StoppedVM == nil || s.Write == nil || s.NodeID == nil || !id(o.Request) {
		return tasks.StoppedVM{}, tasks.ErrVMTask
	}
	j := tasks.StoppedVM{Order: o, Node: s.NodeID()}
	caller, remote := ctx.Value(callerAccessKey{}).(federation.LinkAccess)
	if remote {
		if o.Initiator == j.Node || o.Initiator != caller.NodeID || !caller.Allow.Workloads || caller.Review == "" {
			return tasks.StoppedVM{}, tasks.ErrVMTask
		}
		j.AccessReview = caller.Review
	} else if o.Initiator != j.Node {
		return tasks.StoppedVM{}, tasks.ErrVMTask
	}
	var err error
	j.Principal, err = s.Write.AdministratorProof(ctx, o.Request)
	if err != nil || s.vmAuthority(ctx, j) != nil {
		return tasks.StoppedVM{}, tasks.ErrVMTask
	}
	return j, nil
}

func (s *Service) vmRequest(job tasks.StoppedVM, active func(context.Context) bool) vmguard.StoppedRequest {
	adapter := s.Write
	session := adapter.AccessRevision()
	return vmguard.StoppedRequest{StateDir: s.Config.StateDir, Order: job.Order, Principal: job.Principal, Session: session,
		Authorize: func(ctx context.Context, o vmguard.StoppedOrder) error {
			if o != job.Order || s.Write != adapter || session == 0 || adapter.AccessRevision() != session ||
				s.vmAuthority(ctx, job) != nil || active != nil && !active(ctx) || adapter.AccessRevision() != session {
				return tasks.ErrVMTask
			}
			return nil
		}}
}

// ReviewStoppedVM and ConfirmStoppedVM are internal calls. They are
// separate from container commands and add no network or browser API.
func (s *Service) ReviewStoppedVM(ctx context.Context, o vmguard.StoppedOrder) (vmguard.StoppedReview, error) {
	var none vmguard.StoppedReview
	if !s.vmGate.TryLock() {
		return none, errVMInUse
	}
	defer s.vmGate.Unlock()
	j, err := s.vmSubmission(ctx, o)
	if err != nil {
		return none, tasks.ErrVMTask
	}
	if j.Node == o.Offer.Grant.Source {
		source, err := s.StoppedVM.Source(ctx, o)
		if err != nil {
			return none, tasks.ErrVMTask
		}
		return source.ReviewStopped(ctx, s.vmRequest(j, nil))
	}
	target, err := s.StoppedVM.Target(ctx, o)
	if err != nil {
		return none, tasks.ErrVMTask
	}
	return target.ReviewStopped(ctx, s.vmRequest(j, nil))
}

func (s *Service) ConfirmStoppedVM(ctx context.Context, o vmguard.StoppedOrder, r vmguard.StoppedReview) (tasks.Task, error) {
	if !s.vmGate.TryLock() {
		return tasks.Task{}, errVMInUse
	}
	defer s.vmGate.Unlock()
	j, err := s.vmSubmission(ctx, o)
	if err != nil {
		return tasks.Task{}, tasks.ErrVMTask
	}
	if existing, ok, err := s.Jobs.FindStoppedVM(ctx, j); err != nil || ok {
		return existing, err
	}
	j.Revision, err = r.Confirm(ctx, s.vmRequest(j, nil))
	if err != nil {
		return tasks.Task{}, tasks.ErrVMTask
	}
	t, err := s.Jobs.EnqueueStoppedVM(ctx, j)
	if err != nil {
		// A response can be lost after a commit. Withdraw only this exact
		// revision. A later run must independently verify both records.
		_ = r.Withdraw(j.Revision)
		return tasks.Task{}, tasks.ErrVMTask
	}
	return t, nil
}

func (s *Service) executeStoppedVM(ctx context.Context, t tasks.Task, raw string, progress func(int, string) error) error {
	if s.StoppedVM == nil || s.Write == nil || progress == nil {
		return tasks.ErrVMTask
	}
	ctx, cancel := context.WithTimeout(s.pinWrite(ctx), 4*time.Hour)
	defer cancel()
	job, err := s.Jobs.RunningStoppedVM(ctx, t, raw)
	if err != nil || s.vmAuthority(ctx, job) != nil {
		return tasks.ErrVMTask
	}
	check := func(ctx context.Context) bool {
		current, err := s.Jobs.RunningStoppedVM(ctx, t, raw)
		return err == nil && current == job
	}
	q := s.vmRequest(job, check)
	p := s.StoppedVM
	if progress(25, "checking approved stopped VM transfer") != nil {
		return tasks.ErrVMTask
	}
	var run func(context.Context, net.Conn, vmguard.StoppedRequest, [32]byte, vmguard.NativeExclusion) error
	if job.Node == job.Order.Offer.Grant.Source {
		src, err := p.Source(ctx, job.Order)
		if err != nil || src.CheckStopped(ctx, q, job.Revision) != nil {
			return tasks.ErrVMTask
		}
		run = src.SendStopped
	} else {
		dst, err := p.Target(ctx, job.Order)
		if err != nil || dst.CheckStopped(ctx, q, job.Revision) != nil {
			return tasks.ErrVMTask
		}
		run = dst.ReceiveStopped
	}
	connect := s.vmConnector()
	if connect == nil {
		return tasks.ErrVMTask
	}
	wire, err := connect(ctx, q.Order)
	if err != nil || wire == nil {
		if wire != nil {
			wire.Close()
		}
		return tasks.ErrVMTask
	}
	if run(ctx, wire, q, job.Revision, p.Native) != nil {
		return tasks.ErrVMTask
	}
	return progress(100, "stopped VM ownership confirmed")
}
