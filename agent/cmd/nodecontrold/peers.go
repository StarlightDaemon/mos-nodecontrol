package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Peer enrollment is a local administrator operation, outside the MOS plugin
// query command directory. Read the invitation from stdin to keep it out of
// process arguments and command history.
func peers(args []string, input io.Reader, out io.Writer) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	version, err := mos.ReadRelease(cfg.MOSReleasePath)
	if err != nil || !mos.Compatible(version) {
		return errors.New("peer management requires a supported MOS release")
	}
	if pool := cfg.StatePoolRoot(); pool != "" {
		mounted, err := mos.IsMountPoint(cfg.MountInfoPath, pool)
		if err != nil || !mounted {
			return errors.New("identity pool is unavailable")
		}
	}
	switch {
	case len(args) == 2 && args[0] == "invite":
		packet, err := federation.Invite(cfg.StateDir, cfg.PeerListen, args[1], time.Now())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, packet)
		return err
	case len(args) == 2 && args[0] == "accept":
		s := bufio.NewScanner(io.LimitReader(input, 8194))
		if !s.Scan() {
			return errors.New("expected an invitation on stdin")
		}
		return federation.Accept(cfg.StateDir, args[1], strings.TrimSpace(s.Text()), time.Now())
	case len(args) == 2 && args[0] == "revoke":
		return federation.Revoke(cfg.StateDir, args[1])
	case len(args) == 1 && args[0] == "list":
		list, err := federation.Peers(cfg.StateDir)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(list)
	default:
		return errors.New("usage: nodecontrold peers invite|accept|revoke FINGERPRINT, or nodecontrold peers list")
	}
}
