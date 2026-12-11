package control

import (
	"errors"
	"os"
	"path/filepath"
)

// The saved choice for workload controls (D-081). A successful "enable"
// saves "on", "lock" saves "off". The choice grants nothing by itself: the
// agent still needs an administrator's MOS session in memory, and every
// check that asks for workload controls asks for that session, as before.
// What the choice changes is the page: when an administrator opens it and
// the agent holds no session, the page hands over the session and enables
// workload controls again without a click. Only the root process reads or
// writes the file; the network process has no access to the state folder.

const ControlsFile = "workload-controls.json"

// controlsAutomatic is the activity detail of an enable that the page made
// by itself because the saved choice was on.
const controlsAutomatic = "automatic"

type controlsFile struct {
	Version int  `json:"version"`
	Wanted  bool `json:"wanted"`
}

// ControlsWanted says whether an administrator left workload controls on
// on this server; false when the file is missing or damaged.
func ControlsWanted(dir string) bool {
	var f controlsFile
	return dir != "" && readJSON(filepath.Join(dir, ControlsFile), 1<<10, &f) == nil && f.Wanted
}

// ControlsWanted is the saved choice of this server.
func (s *Service) ControlsWanted() bool { return ControlsWanted(s.Config.StateDir) }

// saveControlsWanted saves the choice. Saving "off" falls back to removing
// the file, because a missing file reads as off: Lock must hold even when
// the file cannot be rewritten.
func (s *Service) saveControlsWanted(on bool) error {
	tagsMu.Lock()
	defer tagsMu.Unlock()
	err := writeJSON(s.Config.StateDir, ControlsFile, controlsFile{Version: 1, Wanted: on})
	if err != nil && !on {
		if e := os.Remove(filepath.Join(s.Config.StateDir, ControlsFile)); e == nil || errors.Is(e, os.ErrNotExist) {
			return nil
		}
	}
	return err
}
