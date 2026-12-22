package control

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

var (
	errComposeStorage = errors.New("verify that each Compose volume is on the selected pool and plan again")
	composeVolumeKey  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
)

func (s *Service) checkComposeMount(ctx context.Context, p composePlacement, source bool) error {
	if !source {
		return s.destinationProtection(ctx, nil, p.ProtectedCompose)
	}
	protected, err := s.transferProtection(ctx, nil)
	if err != nil || protected != p.ProtectedCompose {
		return errSourceProtection
	}
	return nil
}

// Registration can precede the first ownership record. Preserve an earlier
// requirement on that project even across an interrupted preparation.
func (s *Service) checkComposePlacement(ctx context.Context, p composePlacement, source bool) error {
	if err := s.checkComposeMount(ctx, p, source); err != nil {
		return err
	}
	if err := s.recordedProtection(p.ID, "compose", p.ProtectedCompose); err != nil {
		return err
	}
	profiles, err := s.profiles()
	if err != nil {
		return err
	}
	for _, old := range profiles {
		if old.ID == p.ID && old.ProtectedCompose && !p.ProtectedCompose {
			if source {
				return errSourceProtection
			}
			return errDestinationProtection
		}
	}
	return nil
}

func (s *Service) composeVolume(ctx context.Context, name, key string) (string, error) {
	if !composeVolumeKey.MatchString(key) {
		return "", errComposeStorage
	}
	path, err := s.nativeRead(ctx, "docker", "volume", "inspect", "--format", "{{.Mountpoint}}", "compose_"+name+"_"+key)
	if err != nil || !filepath.IsAbs(path) {
		return "", errComposeStorage
	}
	if _, err = mos.InspectDirectory(s.Config.MountInfoPath, s.Config.PoolMountPath(), path); err != nil {
		return "", errComposeStorage
	}
	return path, nil
}

// Resolve only local Docker names from the validated source model. The
// runtime independently checks volume ownership, driver and mount identity
// before a stop, at export and at import. Never send the mountpoint.
func (s *Service) checkComposeVolumes(ctx context.Context, p composePlacement) error {
	var spec struct {
		Volumes []string `json:"volumes"`
	}
	if json.Unmarshal(p.Spec, &spec) != nil || len(spec.Volumes) > 256 {
		return errComposeStorage
	}
	for _, key := range spec.Volumes {
		if _, err := s.composeVolume(ctx, p.Name, key); err != nil {
			return errComposeStorage
		}
	}
	return nil
}
