package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// mayStart is the read-only decision invoked by the managed LXC pre-start hook.
// Start checks pass the workload ID alone and check the container name
// themselves (migration.GateScript), so 0.9.20's program still decides for
// them after going back. The two-argument form (ID and container name) was
// written only by development builds before the start-up rewrite: the
// container LXC is starting must have that name (LXC passes it in LXC_NAME),
// so a copy or a backup restored under another name is refused.
func mayStart(args []string) error {
	if len(args) != 1 && len(args) != 2 || len(args) == 2 && !migration.ValidContainerName(args[1]) {
		return errors.New("usage: nodecontrold may-start WORKLOAD_UUID [CONTAINER_NAME]")
	}
	if len(args) == 2 {
		if got := os.Getenv("LXC_NAME"); got != args[1] {
			return fmt.Errorf("start refused: container %q carries the MOS NodeControl start check of container %q, so it is a copy, a backup restored under another name, or a renamed container. "+
				"If %s runs on another server, starting this copy would run it twice. See \"A copy of a managed container does not start\" in the MOS NodeControl troubleshooting guide", got, args[1], args[1])
		}
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	// Each refusal says its cause: the line goes into the container's start
	// log, and "it could not be confirmed" asks for a different step than
	// "it belongs elsewhere".
	const unconfirmed = ", so MOS NodeControl cannot confirm that this container belongs on this server. Nothing was changed. "
	v, err := mos.ReadRelease(cfg.MOSReleasePath)
	if err != nil || !mos.Compatible(v) {
		return migration.Refused("start refused: this MOS version is not one the installed MOS NodeControl supports, or it could not be read" + unconfirmed +
			"Update MOS NodeControl, then start the container again")
	}
	if pool := cfg.StatePoolRoot(); pool != "" {
		present, err := mos.IsMountPoint(cfg.MountInfoPath, pool)
		if err != nil || !present {
			return migration.Refused("start refused: the pool that holds MOS NodeControl's records is not mounted" + unconfirmed +
				"Start the container again when the pool is mounted")
		}
	}
	id, _, err := identity.Signer(cfg.StateDir)
	if err != nil || cfg.ExpectedNodeID != "" && id.NodeID != cfg.ExpectedNodeID {
		return migration.Refused("start refused: this server's MOS NodeControl identity is missing or is not the expected one" + unconfirmed +
			"See \"Identity damaged or changed\" in the MOS NodeControl troubleshooting guide")
	}
	ledger := migration.Ledger{Dir: filepath.Join(cfg.StateDir, "authority"), Node: id.NodeID}
	if !ledger.MayStart(args[0]) {
		return migration.Refused("start refused: by MOS NodeControl's record this container may not start on this server: it was moved to another server, a move of it is not finished, or its record cannot be read. " +
			"Starting it here could run it twice. See Manage → Moves on the MOS NodeControl page of this server")
	}
	return nil
}

// gates lists this server's LXC start checks: workload, container name,
// whether the decision program would allow a start here now, and the form of
// the check. Read-only; used before uninstalling (docs/INSTALL.md).
func gates(w io.Writer) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	list, err := migration.Gates(cfg.StateDir)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		_, err = fmt.Fprintln(w, "no start checks on this server")
		return err
	}
	id, _, idErr := identity.Signer(cfg.StateDir)
	for _, g := range list {
		may := "no"
		if idErr == nil && (migration.Ledger{Dir: filepath.Join(cfg.StateDir, "authority"), Node: id.NodeID}).MayStart(g.ID) {
			may = "yes"
		}
		name := g.Name
		if name == "" {
			name = "-"
		}
		if _, err := fmt.Fprintf(w, "%s container=%s may-start-here=%s form=%s\n", g.ID, name, may, g.Form); err != nil {
			return err
		}
	}
	return nil
}
