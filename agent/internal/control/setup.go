package control

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

var poolName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]*$")

func (s *Service) setupPools() ([]string, error) {
	entries, err := os.ReadDir(s.Config.PoolsRoot)
	if err != nil {
		return nil, err
	}
	pools := []string{}
	for _, entry := range entries {
		path := filepath.Join(s.Config.PoolsRoot, entry.Name())
		if !entry.IsDir() || !poolName.MatchString(entry.Name()) {
			continue
		}
		mounted, err := mos.IsExt4Mount(s.Config.MountInfoPath, path)
		if err == nil && mounted {
			pools = append(pools, entry.Name())
		}
	}
	return pools, nil
}

// Set only the first task pool. Changing it afterwards would strand durable jobs.
func (s *Service) firstPool(name string) error {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if s.Config.LogPool != "" {
		return errors.New("task storage is already configured")
	}
	pools, err := s.setupPools()
	if err != nil || !slices.Contains(pools, name) {
		return errors.New("select a mounted ext4 MOS pool")
	}
	settings := map[string]json.RawMessage{}
	raw, err := os.ReadFile(s.Config.SettingsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && (json.Unmarshal(raw, &settings) != nil || settings == nil) {
		return errors.New("invalid existing MOS plugin settings")
	}
	var old string
	if b, ok := settings["logPool"]; ok && (json.Unmarshal(b, &old) != nil || old != "" && old != name) {
		return errors.New("storage was changed by another administrator")
	}
	if s.Config.NeedsPoolSetup {
		state := filepath.Join(s.Config.PoolsRoot, name, ".mos-nodecontrol", "identity")
		anchor, e := mos.OpenPoolDir(s.Config.MountInfoPath, filepath.Join(s.Config.PoolsRoot, name), "identity")
		if e != nil {
			return e
		}
		defer anchor.Close()
		entries, e := os.ReadDir(anchor.Path())
		if e != nil || len(entries) > 0 || !anchor.Mounted() {
			return errors.New("selected pool has existing node state; restore its identity before setup")
		}
		settings["stateDir"], err = json.Marshal(state)
		if err != nil {
			return err
		}
	}
	settings["logPool"], err = json.Marshal(name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Config.SettingsPath)
	f, err := os.CreateTemp(dir, ".nodecontrol-settings-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(settings); err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	if err = os.Rename(f.Name(), s.Config.SettingsPath); err != nil {
		return err
	}
	return syncDir(dir)
}
