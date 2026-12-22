package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Each ticket belongs to one actor and action. No ticket is persisted.
// Signed peer disconnects have their own set, bound to the reviewed link.
type localReviews struct {
	mu      sync.Mutex
	pending map[string]localReview
}
type localReview struct {
	actor, action, proof string
	until                time.Time
}
type approvalReview struct {
	ID    string `json:"review_id"`
	Until string `json:"review_until"`
}

var errApprovalStale = errors.New("the local approval expired or the reviewed facts changed. Check again before confirming")

func approvalProof(parts ...any) string {
	raw, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	return definitionHash(raw)
}

func (s *Service) sameLogin(parent context.Context, actor, session string) bool {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	current, err := s.Federation.Inventory.VerifyAdministrator(ctx, session)
	return err == nil && actor != "" && current == actor && ctx.Err() == nil
}

// Recheck after slow native or peer reads, before disclosing the result
// or acting on it. A login that expired while waiting cannot confirm.
func (s *Service) reviewCurrent(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) bool {
	if !s.sameLogin(r.Context(), actor, req.Token) {
		// A failed confirmation must not become reusable if MOS starts
		// answering again. An empty proof can only invalidate a ticket.
		var action, key string
		switch {
		case req.Action == chooseStorage && req.Storage != nil:
			action, key = chooseStorage, req.Storage.Review
		case req.Action == approveReturn && req.Return != nil:
			action, key = approveReturn, req.Return.Review
		case req.Action == "remove":
			action, key = reviewRemoval, req.RemovalReview
		}
		if key != "" {
			_ = s.approvals.take(actor, req.Token, action, key, "", time.Now())
		}
		http.Error(w, "refresh the MOS administrator session", http.StatusForbidden)
		return false
	}
	return true
}

// Keep the session itself and any standalone session identifier out
// of the pending map. Bind only this action's local evidence.
func loginProof(session, proof string) string {
	if session == "" || proof == "" {
		return ""
	}
	return approvalProof(definitionHash([]byte(session)), proof)
}

// A local administrator must also present the same MOS login for the
// review and confirmation, even when the account has not changed.
type adminReviews struct{ localReviews }

func (b *adminReviews) issue(actor, session, action, proof string, now time.Time) (*approvalReview, error) {
	return b.localReviews.issue(actor, action, loginProof(session, proof), now)
}

func (b *adminReviews) take(actor, session, action, key, proof string, now time.Time) error {
	return b.localReviews.take(actor, action, key, loginProof(session, proof), now)
}

func (b *localReviews) issue(actor, action, proof string, now time.Time) (*approvalReview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if actor == "" || action == "" || proof == "" {
		return nil, errApprovalStale
	}
	if b.pending == nil {
		b.pending = make(map[string]localReview)
	}
	for key, entry := range b.pending {
		if !now.Before(entry.until) || (entry.actor == actor && entry.action == action) {
			delete(b.pending, key)
		}
	}
	if len(b.pending) >= maxReviews {
		return nil, errors.New("too many outstanding local reviews. Wait five minutes before trying again")
	}
	key, until := uuid.NewString(), now.Add(reviewLifetime)
	b.pending[key] = localReview{actor, action, proof, until}
	return &approvalReview{key, until.UTC().Format(time.RFC3339)}, nil
}

func (b *localReviews) take(actor, action, key, proof string, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.pending[key]
	if !ok || r.actor != actor || r.action != action {
		return errApprovalStale
	}
	delete(b.pending, key)
	if !now.Before(r.until) || proof == "" || r.proof != proof {
		return errApprovalStale
	}
	return nil
}
