package control

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The sealed local command must name a fresh preview. A ticket from one
// administrator or action cannot authorize another. No ticket is persisted.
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
