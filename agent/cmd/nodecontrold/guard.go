package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// mayStart is the read-only decision invoked by the managed LXC pre-start hook.
func mayStart(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nodecontrold may-start WORKLOAD_UUID")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	v, err := mos.ReadRelease(cfg.MOSReleasePath)
	if err != nil || !mos.Compatible(v) {
		return migration.ErrAuthority
	}
	if pool := cfg.StatePoolRoot(); pool != "" {
		present, err := mos.IsMountPoint(cfg.MountInfoPath, pool)
		if err != nil || !present {
			return migration.ErrAuthority
		}
	}
	id, _, err := identity.Signer(cfg.StateDir)
	if err != nil || cfg.ExpectedNodeID != "" && id.NodeID != cfg.ExpectedNodeID {
		return migration.ErrAuthority
	}
	ledger := migration.Ledger{Dir: filepath.Join(cfg.StateDir, "authority"), Node: id.NodeID}
	if !ledger.MayStart(args[0]) {
		return migration.ErrAuthority
	}
	return nil
}
