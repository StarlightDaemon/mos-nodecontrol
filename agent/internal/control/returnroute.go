package control

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// A -> B -> C. A can accept preparation from C after a local review
// of B's completed handoff and C's current ownership of the same epoch.
// This is never an alternative to fencing, preparation or activation.
const approveReturn = "return-approve"

var (
	errReturnState = errors.New("verify that this server moved the workload away and the next two servers completed exactly one further handoff")
	errReturnProof = errors.New("the last destination and current owner could not confirm the same completed handoff. Check their versions, links, controls and move history")
	errReturnPeer  = errors.New("the local owner must approve this additional destination. For a direct return, review the route under Manage → Moves on the former owner")
)

type returnQuestion struct {
	Workload string `json:"workload"`
	Kind     string `json:"kind"`
	Via      string `json:"via"`
	Owner    string `json:"owner"`
	Epoch    uint64 `json:"epoch"`
	Receipt  string `json:"receipt,omitempty"`
}
type returnEvidence struct {
	Receipt string `json:"receipt"`
	Binding string `json:"binding"`
}

func validProof(digest string) bool {
	raw, err := hex.DecodeString(digest)
	return err == nil && len(raw) == 32
}

// The previous destination vouches only for a workload it knows the
// requesting server shared. The owner requires the matching receipt
// first. The guest definition and the actual grant never leave the host.
func (s *Service) returnProof(actor string, w http.ResponseWriter, r *http.Request) {
	var q returnQuestion
	if err := decode(http.MaxBytesReader(w, r.Body, 1024), &q); err != nil ||
		!id(q.Workload) || !id(q.Via) || !id(q.Owner) || q.Owner == q.Via || q.Epoch < 3 ||
		q.Via == actor || q.Owner == actor || (q.Kind != "lxc" && q.Kind != "compose") {
		write(w, nil, errReturnProof)
		return
	}
	p, err := s.profile(q.Workload, "")
	if err != nil || p.Kind != q.Kind || s.writeAuthority(r.Context(), actor) != nil {
		write(w, nil, errReturnProof)
		return
	}
	phase, epoch, g, err := s.ledger().Inspect(p.ID)
	if err != nil || epoch != q.Epoch || g.Workload != p.ID || g.Source != q.Via || g.Destination != q.Owner || g.Epoch != epoch {
		write(w, nil, errReturnProof)
		return
	}
	receipt := approvalProof(g)
	via := s.NodeID() == q.Via && migration.TransferComplete(phase) && q.Receipt == "" &&
		slices.Contains(p.Peers, actor) && slices.Contains(p.Peers, q.Owner)
	owner := s.NodeID() == q.Owner && phase == "owner" && q.Receipt == receipt && slices.Contains(p.Peers, q.Via)
	if (!via && !owner) || !validProof(receipt) || callerReview(r.Context()) == "" {
		write(w, nil, errReturnProof)
		return
	}
	// Source preparation can legitimately add the former owner as
	// a peer. All its placement facts must still match the review.
	p.Peers = nil
	write(w, returnEvidence{receipt, approvalProof(callerReview(r.Context()), p, phase, receipt)}, nil)
}

type returnRequest struct {
	Workload string `json:"workload"`
	Owner    string `json:"owner"`
	Review   string `json:"review_id"`
	Confirm  bool   `json:"confirm"`
}
type returnView struct {
	Workload    string          `json:"workload"`
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	Via         string          `json:"via"`
	Owner       string          `json:"owner"`
	Fingerprint string          `json:"fingerprint"`
	Epoch       uint64          `json:"epoch"`
	Review      *approvalReview `json:"review,omitempty"`
	Pending     *approvalReview `json:"pending,omitempty"`
}

type returnPermit struct {
	owner, revision, binding, local string
	until                           time.Time
}
type returnBook struct {
	mu      sync.Mutex
	pending map[string]returnPermit
}

func (b *returnBook) lookup(workload string, now time.Time) (returnPermit, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.pending[workload]
	if ok && !now.Before(p.until) {
		delete(b.pending, workload)
		return returnPermit{}, false
	}
	return p, ok
}
func (b *returnBook) allow(workload string, p returnPermit, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = make(map[string]returnPermit)
	}
	for key, v := range b.pending {
		if !now.Before(v.until) {
			delete(b.pending, key)
		}
	}
	if _, ok := b.pending[workload]; ok || len(b.pending) >= maxReviews {
		return errors.New("a return is already pending or the local limit was reached. Refresh or wait five minutes")
	}
	b.pending[workload] = p
	return nil
}
func (b *returnBook) take(workload, owner, revision string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.pending[workload]
	if !ok || p.owner != owner || p.revision != revision {
		return false
	}
	delete(b.pending, workload)
	return now.Before(p.until)
}

func (s *Service) returnLocal(p Profile, owner string) (returnView, string, error) {
	var v returnView
	phase, epoch, g, err := s.ledger().Inspect(p.ID)
	if err != nil || !migration.TransferComplete(phase) || g.Source != s.NodeID() || g.Workload != p.ID ||
		epoch != g.Epoch || epoch >= ^uint64(0)-1 || !id(owner) || owner == s.NodeID() ||
		slices.Contains(p.Peers, owner) || !slices.Contains(p.Peers, g.Destination) {
		return v, "", errReturnState
	}
	forwarder, err := s.requireAccess(g.Destination, "return-proof")
	if err != nil {
		return v, "", errReturnProof
	}
	peer, err := s.requireAccess(owner, "return-proof")
	if err != nil {
		return v, "", errReturnProof
	}
	v = returnView{Workload: p.ID, Name: p.Name, Kind: p.Kind, Via: g.Destination, Owner: owner, Fingerprint: peer.Fingerprint, Epoch: epoch + 1}
	return v, approvalProof(s.NodeID(), p, phase, g, forwarder, peer), nil
}

func (s *Service) verifyReturn(ctx context.Context, p Profile, owner string) (returnView, returnPermit, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var permit returnPermit
	v, local, err := s.returnLocal(p, owner)
	if err != nil {
		return v, permit, err
	}
	if busy, err := s.maintenance(); err != nil || busy || s.writeAuthority(ctx, owner) != nil {
		return v, permit, errors.New("direct return requires local workload controls and a server out of maintenance")
	}
	if err := s.checkStorage(ctx, p); err != nil {
		return v, permit, err
	}
	q := returnQuestion{Workload: p.ID, Kind: p.Kind, Via: v.Via, Owner: owner, Epoch: v.Epoch}
	var prior, current returnEvidence
	if s.rpc(ctx, v.Via, "return-proof", q, &prior) != nil || !validProof(prior.Receipt) || !validProof(prior.Binding) {
		return v, permit, errReturnProof
	}
	q.Receipt = prior.Receipt
	if s.rpc(ctx, owner, "return-proof", q, &current) != nil || current.Receipt != prior.Receipt || !validProof(current.Binding) {
		return v, permit, errReturnProof
	}
	if _, after, err := s.returnLocal(p, owner); err != nil || after != local || s.writeAuthority(ctx, owner) != nil {
		return v, permit, errReturnProof
	}
	permit.owner, permit.local, permit.binding = owner, local, approvalProof(local, prior, current)
	return v, permit, nil
}

func (s *Service) pendingReturn(p Profile, owner string) (returnPermit, bool) {
	pending, ok := s.returns.lookup(p.ID, time.Now())
	if !ok || pending.owner != owner {
		return returnPermit{}, false
	}
	_, local, err := s.returnLocal(p, owner)
	return pending, err == nil && local == pending.local
}

// Called with runtimeMu before writing a template. Both signed answers
// must still agree. The permission is consumed only by the identical
// profile in addPlacement, where the peer is recorded for recovery.
func (s *Service) incomingRoute(ctx context.Context, workload, name, kind, peer string) (string, error) {
	saved, err := s.savedProfile(kind, name)
	if err != nil {
		return "", err
	}
	if saved == nil {
		return "", nil
	}
	if saved.ID != workload {
		return "", errReturnState
	}
	if slices.Contains(saved.Peers, peer) {
		return "", nil
	}
	pending, ok := s.pendingReturn(*saved, peer)
	if !ok {
		return "", errReturnPeer
	}
	_, current, err := s.verifyReturn(ctx, *saved, peer)
	if err != nil || current.binding != pending.binding {
		return "", errReturnProof
	}
	return pending.revision, nil
}

func (s *Service) returnDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	c := req.Return
	if c == nil || !id(c.Workload) || !id(c.Owner) {
		write(w, nil, errReturnState)
		return
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if req.Action == "return-cancel" {
		if !s.reviewCurrent(w, r, actor, req) {
			return
		}
		if !c.Confirm || !s.returns.take(c.Workload, c.Owner, c.Review, time.Now()) {
			write(w, nil, errApprovalStale)
			return
		}
		s.audit(audit.ReturnRoute, audit.Administrator, c.Workload, "cancelled")
		write(w, true, nil)
		return
	}
	p, err := s.profile(c.Workload, "")
	if err != nil {
		write(w, nil, errReturnState)
		return
	}
	if existing, ok := s.returns.lookup(p.ID, time.Now()); ok {
		// Let an administrator cancel an unused approval even if a peer
		// is no longer reachable. This view makes no ownership claim.
		if req.Action != "return-check" {
			write(w, nil, errApprovalStale)
			return
		}
		if !s.reviewCurrent(w, r, actor, req) {
			return
		}
		write(w, returnView{Workload: p.ID, Name: p.Name, Kind: p.Kind, Owner: existing.owner,
			Pending: &approvalReview{existing.revision, existing.until.UTC().Format(time.RFC3339)}}, nil)
		return
	}
	v, permit, err := s.verifyReturn(r.Context(), p, c.Owner)
	if err != nil {
		write(w, nil, err)
		return
	}
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	now := time.Now()
	if req.Action == "return-check" {
		v.Review, err = s.approvals.issue(actor, req.Token, approveReturn, permit.binding, now)
		write(w, v, err)
		return
	}
	if !c.Confirm || s.approvals.take(actor, req.Token, approveReturn, c.Review, permit.binding, now) != nil {
		write(w, nil, errApprovalStale)
		return
	}
	permit.revision, permit.until = uuid.NewString(), now.Add(reviewLifetime)
	if err = s.returns.allow(p.ID, permit, now); err != nil {
		write(w, nil, err)
		return
	}
	v.Pending = &approvalReview{permit.revision, permit.until.UTC().Format(time.RFC3339)}
	s.audit(audit.ReturnRoute, audit.Administrator, p.ID, "approved")
	write(w, v, nil)
}
