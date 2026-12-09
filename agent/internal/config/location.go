package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// MOS removes the plugin's settings during uninstall. Keep the last known
// identity location and ID beside the plugin store so a reinstall can recover
// the original authority ledger. No credentials are part of this record.
const recoveryPath = "/boot/optional/mos-nodecontrol-location.json"

// RecoveryPath is where that record is, for messages to the operator.
const RecoveryPath = recoveryPath

type location struct{ StateDir, LogPool, PeerListen, NodeID string }

func (c *Config) restoreLocation(path string) error {
	raw, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	var saved location
	if json.Unmarshal(raw, &saved) != nil || !filepath.IsAbs(saved.StateDir) || len(saved.NodeID) != 36 {
		return errors.New("invalid saved node identity location")
	}
	if c.StateDir != DefaultStateDir && c.StateDir != saved.StateDir {
		return errors.New("configured state directory conflicts with the saved node identity")
	}
	c.StateDir = saved.StateDir
	c.ExpectedNodeID = saved.NodeID
	if c.LogPool == "" {
		c.LogPool = saved.LogPool
	}
	if c.PeerListen == "" {
		c.PeerListen = saved.PeerListen
	}
	return nil
}
func (c *Config) RememberLocation(id string) error {
	if c.locationPath == "" {
		return nil
	}
	return c.saveLocation(c.locationPath, id)
}
func (c *Config) saveLocation(path, id string) error {
	raw, e := json.Marshal(location{c.StateDir, c.LogPool, c.PeerListen, id})
	if e != nil {
		return e
	}
	old, e := os.ReadFile(path)
	if e == nil && bytes.Equal(old, raw) {
		return nil
	}
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	dir := filepath.Dir(path)
	f, e := os.CreateTemp(dir, ".nodecontrol-location-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(raw); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
