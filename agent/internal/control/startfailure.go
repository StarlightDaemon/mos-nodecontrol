package control

import "path/filepath"

// Why the last start of a workload on this server failed (OL-064, D-049).
// The runtime helper writes one fixed word per workload into the plugin's
// root-only start-log folder; LXC's own log sits next to it. The agent reads
// only that word, checks it against the fixed list and reports it with the
// log's path. It never reads the log.
var startClasses = map[string]bool{
	"gate": true, "config": true, "network": true, "rootfs": true,
	"exited": true, "unhealthy": true, "oom": true, "missing": true, "port": true, "unknown": true,
}

func (s *Service) startFailure(p Profile) (class, log string) {
	if !id(p.ID) {
		return "", ""
	}
	dir := filepath.Join(s.Config.StateDir, "startlogs")
	b, err := readSmall(filepath.Join(dir, p.ID+".start"), 16)
	if err != nil || len(b) == 0 {
		return "", ""
	}
	class = string(b)
	if !startClasses[class] {
		class = "unknown"
	}
	if p.Kind == "lxc" {
		log = filepath.Join(dir, p.ID+".log")
	}
	return class, log
}
