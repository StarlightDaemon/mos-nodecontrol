package dockercheck

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Called only after checking the template and every runtime mapping.
// A common prefix is a candidate pool, not evidence of a mount.
func bindPool(mounts []mount) (string, []string) {
	var pool string
	var paths []string
	for _, m := range mounts {
		rest, ok := strings.CutPrefix(m.Source, "/mnt/")
		name, rel, child := strings.Cut(rest, "/")
		if !ok || !child || !namePattern.MatchString(name) || !cleanPath(m.Source) || !strings.Contains(rel, "/") || strings.HasPrefix(rel, ".mos-nodecontrol/") {
			return "", nil
		}
		selected := filepath.Join("/mnt", name)
		if pool != "" && pool != selected {
			return "", nil
		}
		pool = selected
		paths = append(paths, m.Source)
	}
	return pool, paths
}

func (p Probe) storage(ctx context.Context, pool string, paths []string) mos.BindStorage {
	if p.binds != nil {
		return p.binds(ctx, pool, paths)
	}
	return mos.InspectBindStorage(ctx, "/proc/self/mountinfo", pool, paths)
}

func (r *Report) storage(pool string, protection mos.Protection) {
	const label = "Bind storage"
	switch {
	case pool == "":
		r.record(label, "blocked", "Use dedicated application folders on one supported pool. Separate system folders from application data.")
	case protection == mos.ActiveLUKS2:
		r.record(label, "observed", "The bind folders are on one active LUKS2 pool. Require equivalent protection on the destination and for any working copies.")
	case protection == mos.DirectDevice:
		r.record(label, "observed", "The bind folders are on one direct device. Encryption below this server cannot be verified here.")
	default:
		r.record(label, "unknown", "Could not verify a single mounted pool and its backing device. Check for missing folders, links, additional mounts or another path to the same storage.")
	}
}
