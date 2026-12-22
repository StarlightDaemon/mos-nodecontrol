package control

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/dockercheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// dockerDesktop is local and on demand. There is no peer request,
// destination authority, automatic polling or saved job for this read.
func (s *Service) dockerDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	w.Header().Set("Cache-Control", "no-store")
	name, ok := strings.CutPrefix(req.Ref, "docker/")
	local := desktopRequest{Action: "docker-check", Ref: req.Ref, Token: req.Token}
	if !ok || !inventory.ValidAction("docker", name, "start") || !reflect.DeepEqual(req, local) {
		write(w, nil, errors.New("select a local standalone Docker container"))
		return
	}
	if !s.dockerGate.TryLock() {
		write(w, nil, errors.New("another Docker check is running on this server"))
		return
	}
	defer s.dockerGate.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	report, err := s.dockerCheck.Compare(ctx, name)
	if err != nil {
		write(w, nil, dockercheck.ErrUnavailable)
		return
	}
	// An administrator session may expire during native checks.
	again, err := s.Federation.Inventory.VerifyAdministrator(ctx, req.Token)
	if err != nil || again != actor || ctx.Err() != nil {
		http.Error(w, "refresh the MOS administrator session", http.StatusForbidden)
		return
	}
	write(w, report, nil)
}
