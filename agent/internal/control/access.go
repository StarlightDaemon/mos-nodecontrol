package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

var errLinkChanged = errors.New("the linked server's permissions have changed, review the request again")

type callerAccessKey struct{}

func callerReview(ctx context.Context) string {
	a, _ := ctx.Value(callerAccessKey{}).(federation.LinkAccess)
	return a.Review
}

// Every route is checked on the receiving host, after signature verification.
// A control grant never enables another independent capability.
func (s *Service) requireAccess(actor, path string) (federation.LinkAccess, error) {
	a, err := federation.AccessFor(s.Config.StateDir, actor)
	if err != nil {
		return a, errors.New("peer is no longer enrolled or its permissions cannot be read")
	}
	p := a.Allow
	var allowed bool
	var label string
	switch path {
	case "disconnect", "disconnect-check":
		return a, nil // a peer may remove its own link
	case "command", "tags", "links", "removal-notice", "vm-host":
		allowed, label = p.Inventory, "inventory"
	case "terminal":
		allowed, label = p.Terminal, "terminal"
	case "deploy":
		allowed, label = p.Deploy, "Compose deployment"
	case "maintenance", "maintenance-ticket":
		allowed, label = p.Maintenance, "host maintenance"
	default:
		allowed, label = p.Workloads, "workload control"
	}
	if !allowed {
		return a, fmt.Errorf("%s permission required for this link on the receiving server (Manage → Linked servers)", label)
	}
	return a, nil
}

func (s *Service) checkAccess(ctx context.Context, actor, path string) error {
	a, err := s.requireAccess(actor, path)
	if err != nil {
		return err
	}
	if prior, ok := ctx.Value(callerAccessKey{}).(federation.LinkAccess); ok && prior.NodeID == actor && prior.Review != a.Review {
		return errLinkChanged
	}
	return nil
}

func accessWords(p federation.Permissions) string {
	allow := []string{"summary"}
	for _, entry := range []struct {
		on   bool
		name string
	}{{p.Inventory, "inventory"}, {p.Workloads, "workloads"}, {p.Maintenance, "host maintenance"}, {p.Deploy, "Compose deployment"}, {p.Terminal, "terminal"}} {
		if entry.on {
			allow = append(allow, entry.name)
		}
	}
	return strings.Join(allow, ", ")
}

// Only Desktop calls this after the sealed request and MOS administrator
// session have been verified. No peer or network helper can edit this list.
func (s *Service) desktopAccess(w http.ResponseWriter, req desktopRequest) {
	var err error
	switch req.Action {
	case "access-set":
		if req.Access == nil {
			write(w, nil, errors.New("select and review a linked server"))
			return
		}
		if err = federation.SetAccess(s.Config.StateDir, *req.Access); err == nil {
			s.audit(audit.PeerAccess, audit.Administrator, req.Access.Fingerprint, accessWords(req.Access.Allow))
		}
	case "access-suspend":
		if err = federation.SuspendRemote(s.Config.StateDir); err == nil {
			s.audit(audit.PeerAccess, audit.Administrator, "", "remote control suspended for all links")
		}
	}
	if err != nil {
		write(w, nil, err)
		return
	}
	rows, err := federation.ReviewAccess(s.Config.StateDir)
	write(w, rows, err)
}
