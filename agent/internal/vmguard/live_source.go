package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// LiveQualification runs inside the trusted local worker. Verify the
// exact active task, administrator, placement, CPU and transport, and
// continuous protection from other writers, starts and resumes. Return
// a stable measurement of those local decisions. This bounded callback
// also runs under exclusion and must never reenter the ledger.
type LiveQualification func(ctx context.Context, p migration.LiveProposal, source bool) ([32]byte, error)

func (q LiveQualification) evidence(ctx context.Context, p migration.LiveProposal, source bool) ([32]byte, error) {
	deadline, ok := ctx.Deadline()
	if _, err := p.Digest(); err != nil || q == nil || ctx.Err() != nil || !ok || !deadline.After(time.Now()) {
		return [32]byte{}, ErrTransfer
	}
	value, err := q(ctx, p, source)
	if err != nil || value == ([32]byte{}) || ctx.Err() != nil {
		return [32]byte{}, ErrTransfer
	}
	return value, nil
}

// LiveSender obtains the running guest from the protected boot catalog.
// No name, disk path or invocation is taken from the peer.
type LiveSender struct {
	host    recoveryHost
	name    string
	qualify LiveQualification
}

func (LiveSender) String() string     { return "[local live VM source]" }
func (s LiveSender) GoString() string { return s.String() }

func NewLiveSender(name string, reader DomainReader, qualify LiveQualification) (LiveSender, error) {
	h, err := localRecovery(reader)
	if err != nil || !vmName.MatchString(name) || qualify == nil {
		return LiveSender{}, ErrTransfer
	}
	return LiveSender{h, name, qualify}, nil
}

type sourceStep func(migration.VMWatch, [32]byte, func() error) error

func (s LiveSender) observe(ctx context.Context, p migration.LiveProposal, step sourceStep) error {
	evidence, err := s.qualify.evidence(ctx, p, true)
	if err != nil || step == nil {
		return ErrTransfer
	}
	err = s.host.withProcess(ctx, s.name, false, func(proc processProof) error {
		if !proc.matchesPlacement(p.Intent, true) {
			return ErrTransfer
		}
		watch, err := proc.guard.WatchNative(proc.binding)
		if err != nil {
			return ErrTransfer
		}
		catalog, err := proc.scope.catalog.encode()
		if err != nil {
			return ErrTransfer
		}
		entry, err := identify(int(proc.scope.file.Fd()), false, uint64(len(catalog)))
		if err != nil {
			return ErrTransfer
		}
		// The process must be identical even across separate observations.
		// A domain id can be recycled. Keep its PID and birth time local.
		raw, _ := json.Marshal(struct {
			Protocol string
			Catalog  [32]byte
			File     object
			PID      int
			Started  uint64
			Evidence [32]byte
		}{"nodecontrol/running-vm/1", sha256.Sum256(catalog), entry,
			proc.peer.pid, proc.started, evidence})
		check := func() error {
			now, err := s.qualify.evidence(ctx, p, true)
			if err != nil || now != evidence || proc.recheck(ctx) != nil || ctx.Err() != nil {
				return ErrTransfer
			}
			return nil
		}
		if check() != nil || step(watch, sha256.Sum256(raw), check) != nil || check() != nil {
			return ErrTransfer
		}
		return nil
	})
	if err != nil || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

func (s LiveSender) Measure(ctx context.Context, p migration.LiveProposal) ([32]byte, error) {
	var value [32]byte
	err := s.observe(ctx, p, func(w migration.VMWatch, host [32]byte, check func() error) error {
		var err error
		value, err = w.MeasureLiveSource(p, host, check)
		return err
	})
	if err != nil {
		return [32]byte{}, ErrTransfer
	}
	return value, nil
}

// An offer requires the separately approved local plan. On an uncertain
// result consult the original ledger before any further action.
func (s LiveSender) offer(ctx context.Context, order migration.LiveOrder, approved migration.LivePlan) (migration.LiveOffer, error) {
	var offer migration.LiveOffer
	err := s.observe(ctx, order.Proposal, func(w migration.VMWatch, host [32]byte, check func() error) error {
		var err error
		offer, err = w.OfferReviewed(order, approved, host, check)
		return err
	})
	if err != nil {
		return migration.LiveOffer{}, ErrTransfer
	}
	return offer, nil
}
