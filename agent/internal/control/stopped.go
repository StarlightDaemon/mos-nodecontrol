package control

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

var lxcAutoStart = regexp.MustCompile(`(?m)^[ \t]*lxc\.start\.auto[ \t]*=[ \t]*1(?:[ \t\r#]|$)`)

type moveExpectation struct {
	review *planProof
	batch  *evacuationCheck
	resume string
	state  string
}

// A move may start from the page, the console or an evacuation. Check the
// native state on all three paths, including after destination preflight.
func (s *Service) currentLXC(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var state string
	var err error
	if s.lxcState != nil {
		state, err = s.lxcState(ctx, name)
	} else {
		state, err = s.nativeRead(ctx, "lxc-info", "-n", name, "-sH")
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if err != nil || (state != "running" && state != "stopped") {
		return "", errors.New("LXC could not confirm running or stopped state. Check the container on the source")
	}
	return state, nil
}

func (s *Service) chooseRunState(ctx context.Context, p Profile, g *migration.Grant, want string) error {
	if p.Kind == "compose" {
		protected, err := s.transferProtection(ctx, nil)
		if err != nil || p.ProtectedCompose && !protected {
			return errSourceProtection
		}
		g.ProtectedCompose = protected
		return nil
	}
	if p.Kind != "lxc" {
		return nil
	}
	protected, err := s.transferProtection(ctx, p.Storage)
	if err != nil || p.ProtectedLXC && !protected {
		return errSourceProtection
	}
	g.ProtectedLXC = protected
	state, err := s.currentLXC(ctx, p.Name)
	if err != nil {
		return err
	}
	if want != "" && want != state {
		return errRunStateChanged
	}
	if state == "running" {
		return nil
	}
	// Never send the optional grant field to an agent that has not
	// advertised the ability to install without starting.
	var reply struct {
		StoppedLXC bool `json:"stopped_lxc"`
	}
	if err := s.rpc(ctx, g.Destination, "command", Command{Node: g.Destination, Operation: "status"}, &reply); err != nil {
		return err
	}
	if !reply.StoppedLXC {
		return errors.New("update the destination before moving a stopped LXC container")
	}
	g.KeepStopped = true
	return nil
}

var errRunStateChanged = errors.New("the container changed state. Check the source and plan the move again")
