package control

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
)

const hostAction = "local-host-change"

type hostSurvey interface {
	Options(context.Context) (hostprep.Options, error)
	Observe(context.Context, hostprep.Request) (hostprep.Facts, error)
}

// No native change driver is installed. Kernel observations can describe
// hazards but cannot establish safe reversal or exclusive use of a disk.
type hostPreparation struct {
	survey hostSurvey
	driver hostprep.Driver
}

type hostRequest struct {
	Node       string            `json:"node"`
	Change     *hostprep.Request `json:"change,omitempty"`
	Review     string            `json:"review_id,omitempty"`
	Confirm    bool              `json:"confirm,omitempty"`
	Initialize bool              `json:"initialize,omitempty"`
	Identity   string            `json:"identity,omitempty"`
	Record     string            `json:"record,omitempty"`
}
type hostStatus struct {
	ID        string             `json:"id"`
	Operation hostprep.Operation `json:"operation"`
	State     hostprep.State     `json:"state"`
}
type hostOptions struct {
	hostprep.Options
	CanChange bool        `json:"can_change"`
	Latest    *hostStatus `json:"latest,omitempty"`
}
type hostPlan struct {
	hostprep.Preview
	Review         *approvalReview `json:"review,omitempty"`
	Initialization bool            `json:"initialization,omitempty"`
}

var errHostPreview = errors.New("host changes are unavailable. Check the local devices and MOS configuration before planning a move")

func (b *localReviews) discardHost(actor, key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, item := range b.pending {
		if item.actor == actor && item.action == hostAction && (key == "" || key == id) {
			delete(b.pending, id)
			return true
		}
	}
	return false
}

func (s *Service) hostOutcome(w http.ResponseWriter, rec hostprep.Receipt, err error) {
	if rec.Valid() {
		s.audit(audit.HostChange, audit.Administrator, rec.ID, string(rec.Operation)+" "+string(rec.State))
		write(w, hostStatus{rec.ID, rec.Operation, rec.State}, err)
		return
	}
	if err == nil {
		err = hostprep.ErrJournal
	}
	write(w, nil, err)
}

// Only Desktop calls this after decrypting the local challenge and
// rechecking the current administrator with MOS. Never route host change
// decisions through control tasks or the peer API.
func (s *Service) hostDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	h := req.Host
	node := s.NodeID()
	if h == nil || h.Node != node || !id(node) || actor == "" {
		write(w, nil, hostprep.ErrRequest)
		return
	}
	if !s.runtimeMu.TryLock() {
		write(w, nil, hostprep.ErrBusy)
		return
	}
	defer s.runtimeMu.Unlock()
	ctx := r.Context()
	var survey hostSurvey = hostprep.Survey{}
	if s.host.survey != nil {
		survey = s.host.survey
	}
	driver := s.host.driver
	plain := !h.Confirm && !h.Initialize && h.Identity == ""
	engine := hostprep.Engine{Driver: driver, Journal: s.Jobs, Current: func(check context.Context, expected string) bool {
		return expected == actor && s.sameLogin(check, actor, req.Token)
	}}
	switch req.Action {
	case "host-cancel":
		if !plain || h.Record != "" || h.Change != nil || !id(h.Review) || !s.approvals.discardHost(actor, h.Review) {
			write(w, nil, errApprovalStale)
			return
		}
		write(w, true, nil)
		return
	case "host-options":
		if !plain || h.Change != nil || h.Record != "" || h.Review != "" {
			write(w, nil, hostprep.ErrRequest)
			return
		}
		options, err := survey.Options(ctx)
		if err != nil || ctx.Err() != nil {
			write(w, nil, hostprep.ErrSurvey)
			return
		}
		response := hostOptions{Options: options, CanChange: driver != nil && s.Jobs != nil}
		if s.Jobs != nil {
			latest, e := s.Jobs.LatestHost(ctx)
			if e != nil || latest.ID != "" && latest.Node != node {
				write(w, nil, hostprep.ErrJournal)
				return
			}
			if latest.ID != "" {
				response.Latest = &hostStatus{latest.ID, latest.Operation, latest.State}
			}
		}
		if s.reviewCurrent(w, r, actor, req) {
			write(w, response, nil)
		}
		return
	case "host-inspect":
		if !plain || h.Change != nil || h.Review != "" || !id(h.Record) || driver == nil || s.Jobs == nil {
			write(w, nil, hostprep.ErrRequest)
			return
		}
		rec, err := engine.Reconcile(ctx, node, h.Record)
		s.hostOutcome(w, rec, err)
		return
	case "host-preview":
		s.approvals.discardHost(actor, "")
		if !plain || h.Review != "" {
			write(w, nil, hostprep.ErrRequest)
			return
		}
	case "host-approve", "host-initialize":
		if driver == nil || s.Jobs == nil || !id(h.Review) || !h.Confirm || h.Initialize != (req.Action == "host-initialize") ||
			h.Initialize != (h.Identity != "") {
			write(w, nil, errApprovalStale)
			return
		}
	default:
		write(w, nil, hostprep.ErrRequest)
		return
	}
	if h.Change == nil || !h.Change.Valid() || h.Record != "" || h.Initialize && h.Change.Operation != hostprep.Create {
		write(w, nil, hostprep.ErrRequest)
		return
	}
	var facts hostprep.Facts
	var err error
	if driver == nil {
		facts, err = survey.Observe(ctx, *h.Change)
		facts.Complete = false
	} else {
		facts, err = driver.Observe(ctx, *h.Change)
	}
	if err != nil || ctx.Err() != nil || driver != nil && facts.Node != node {
		s.approvals.discardHost(actor, h.Review)
		write(w, nil, hostprep.ErrSurvey)
		return
	}
	view, proof, err := hostprep.Evaluate(*h.Change, facts)
	if err != nil {
		write(w, nil, err)
		return
	}
	if !s.reviewCurrent(w, r, actor, req) {
		s.approvals.discardHost(actor, h.Review)
		return
	}
	out := hostPlan{Preview: view}
	if proof != "" {
		if driver == nil || s.Jobs == nil {
			write(w, nil, errHostPreview)
			return
		}
		last, e := s.Jobs.LatestHost(ctx)
		if e != nil || last.ID != "" && (last.Node != node || !last.Final()) {
			s.approvals.discardHost(actor, h.Review)
			write(w, nil, hostprep.ErrBusy)
			return
		}
		// Bind the last completed operation too. Reverting a competing
		// host change to identical settings must invalidate the old review.
		proofFor := func(initialize bool) string {
			return approvalProof(proof, last.ID, initialize)
		}
		if req.Action != "host-preview" {
			if e := s.approvals.take(actor, req.Token, hostAction, h.Review, proofFor(h.Initialize), time.Now()); e != nil {
				write(w, nil, e)
				return
			}
			if !view.Irreversible || h.Initialize {
				if h.Initialize && h.Identity != view.Identity {
					write(w, nil, errApprovalStale)
					return
				}
				rec, e := engine.Submit(ctx, node, actor, *h.Change, proof, h.Identity, last.ID)
				s.hostOutcome(w, rec, e)
				return
			}
			// Accepting a creation proposal grants only a second review.
			// No formatting or registry change has been requested yet.
			out.Initialization = true
		}
		out.Review, err = s.approvals.issue(actor, req.Token, hostAction, proofFor(out.Initialization), time.Now())
	} else if req.Action != "host-preview" {
		s.approvals.discardHost(actor, h.Review)
		write(w, nil, errApprovalStale)
		return
	}
	write(w, out, err)
}
