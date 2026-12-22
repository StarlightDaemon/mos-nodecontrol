package control

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
)

const reviewRemoval = "remove-link"

type affectedProfile struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Phase      string `json:"phase"`
	Unfinished bool   `json:"unfinished"`
}

type removalView struct {
	Node               string                 `json:"node_id"`
	Pin                string                 `json:"fingerprint"`
	Allow              federation.Permissions `json:"allow"`
	Profiles           []affectedProfile      `json:"profiles"`
	ProfilesIncomplete bool                   `json:"profiles_incomplete"`
	Tasks              []tasks.LinkTask       `json:"tasks"`
	TasksIncomplete    bool                   `json:"tasks_incomplete"`
	Notify             []string               `json:"notify"`
	Review             *approvalReview        `json:"review,omitempty"`
}

// This local snapshot grants no ability to move, start or change a
// workload. Missing storage must still permit emergency link revocation.
func (s *Service) removalFacts(ctx context.Context, req desktopRequest) (removalView, federation.LinkAccess, []federation.LinkAccess, string, error) {
	var target federation.LinkAccess
	var others []federation.LinkAccess
	v := removalView{Node: req.ID, Pin: req.Pin, Profiles: []affectedProfile{}, Tasks: []tasks.LinkTask{}, Notify: []string{}}
	if !id(req.ID) || !pinPattern.MatchString(req.Pin) {
		return v, target, nil, "", errLinkChanged
	}
	rows, err := federation.ReviewAccess(s.Config.StateDir)
	if err != nil {
		return v, target, nil, "", errLinkChanged
	}
	for _, row := range rows {
		if row.Fingerprint == req.Pin && row.NodeID == req.ID {
			target, v.Allow = row, row.Allow
		} else if req.Tell {
			others = append(others, row)
			v.Notify = append(v.Notify, row.NodeID)
		}
	}
	if target.Review == "" {
		return v, target, nil, "", errLinkChanged
	}
	var positions []string
	profiles, err := s.profiles()
	v.ProfilesIncomplete = err != nil
	for _, p := range profiles {
		phase, grant, e := s.ledger().Observation(p.ID)
		if !slices.Contains(p.Peers, req.ID) && grant.Source != req.ID && grant.Destination != req.ID {
			if e != nil {
				v.ProfilesIncomplete = true
			}
			continue
		}
		if len(v.Profiles) >= 128 {
			v.ProfilesIncomplete = true
			break
		}
		row := affectedProfile{ID: p.ID, Kind: p.Kind, Name: p.Name, Phase: phase}
		switch phase {
		case "owner", "transferred", "cleaned", "registered":
		default:
			row.Unfinished = true
		}
		if e != nil {
			row.Phase, v.ProfilesIncomplete = "unknown", true
		}
		positions = append(positions, grant.Transaction)
		v.Profiles = append(v.Profiles, row)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	active, err := s.Jobs.LinkTasks(short, req.ID)
	if err != nil {
		v.TasksIncomplete = true
	} else {
		v.Tasks = append(v.Tasks, active...)
	}
	return v, target, others, approvalProof(s.NodeID(), target, others, req.Tell, v, positions), nil
}

func (s *Service) removalDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	v, target, others, proof, err := s.removalFacts(r.Context(), req)
	if err != nil {
		write(w, nil, err)
		return
	}
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	if req.Action == "removal-review" && req.RemovalReview == "" {
		v.Review, err = s.approvals.issue(actor, req.Token, reviewRemoval, proof, time.Now())
		write(w, v, err)
		return
	}
	if req.Action != "remove" || s.approvals.take(actor, req.Token, reviewRemoval, req.RemovalReview, proof, time.Now()) != nil {
		write(w, nil, errApprovalStale)
		return
	}
	// Keep the existing authenticated connection long enough to verify the
	// other end's answer. An unreachable or older peer never vetoes removal.
	remote := s.askDisconnect(r.Context(), target)
	if err = federation.RevokeReviewed(s.Config.StateDir, target); err != nil {
		write(w, nil, errors.New("local removal was not confirmed. Check both servers before reviewing this link again"))
		return
	}
	s.audit(audit.PeerRemoved, audit.Administrator, target.Fingerprint, "here")
	s.dropSuggestions(target.Fingerprint, "")
	if s.ReloadPeers != nil {
		s.ReloadPeers()
	}
	out := map[string]any{"local": true, "remote": remote}
	if req.Tell {
		told, pending := s.tellRemoval(r.Context(), target, others)
		out["told"], out["pending"] = told, pending
	}
	write(w, out, nil)
}

type disconnectConfirmation struct {
	ID string `json:"review_id"`
}

func (s *Service) askDisconnect(parent context.Context, target federation.LinkAccess) bool {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	var ticket disconnectConfirmation
	if err := s.rpc(ctx, target.NodeID, "disconnect-check", struct{}{}, &ticket); err != nil || !id(ticket.ID) {
		return false
	}
	seen, err := federation.AccessFor(s.Config.StateDir, target.NodeID)
	if err != nil || seen != target {
		return false
	}
	var removed bool
	return s.rpc(ctx, target.NodeID, "disconnect", ticket, &removed) == nil && removed
}

// A former link's signed disconnect must never remove a new enrollment.
// The peer can retire only its own link, using one fresh, signed exchange.
func (s *Service) disconnectPeer(w http.ResponseWriter, r *http.Request, path string, access federation.LinkAccess) {
	if r.Method != "POST" {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var q disconnectConfirmation
	if access.Review == "" || decode(http.MaxBytesReader(w, r.Body, 1024), &q) != nil {
		write(w, nil, errApprovalStale)
		return
	}
	proof := approvalProof(s.NodeID(), access)
	if path == "disconnect-check" && q.ID == "" {
		permit, err := s.disconnects.issue(access.NodeID, reviewRemoval, proof, time.Now())
		write(w, permit, err)
		return
	}
	if path != "disconnect" || !id(q.ID) || s.disconnects.take(access.NodeID, reviewRemoval, q.ID, proof, time.Now()) != nil {
		write(w, nil, errApprovalStale)
		return
	}
	err := federation.RevokeReviewed(s.Config.StateDir, access)
	write(w, err == nil, err)
	if err == nil {
		s.audit(audit.PeerRemoved, audit.Peer, access.Fingerprint, "by the other server")
		s.dropSuggestions(access.Fingerprint, "")
		if s.ReloadPeers != nil {
			_ = http.NewResponseController(w).Flush()
			s.ReloadPeers()
		}
	}
}
