package agent

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/usage"
)

// usageTargets lists the workloads to read (D-068): running LXC containers
// from MOS's inventory, and Docker containers from docker's own listing
// (summed by Compose project), asked only when MOS lists running
// containers. A source that cannot be read adds nothing.
func usageTargets(ctx context.Context, inv *inventory.Adapter, docker func(context.Context) (string, error)) []usage.Target {
	out := []usage.Target{}
	if inv == nil {
		return out
	}
	snap := inv.Read(ctx)
	containers := false
	for _, w := range snap.Items {
		if w.Kind == "lxc" && strings.EqualFold(w.State, "running") {
			out = append(out, usage.LXC(w.Name))
		}
		containers = containers || (w.Kind != "lxc" && strings.EqualFold(w.State, "running"))
	}
	// docker is asked only when MOS lists running containers.
	if !containers {
		return out
	}
	if docker == nil {
		docker = dockerList
	}
	if listing, err := docker(ctx); err == nil {
		out = append(out, usage.Docker(listing)...)
	}
	return out
}

// dockerList runs the fixed, read-only docker listing.
func dockerList(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "ps", "--no-trunc", "--format", "{{.ID}}\t{{.Names}}\t{{.Label \"com.docker.compose.project\"}}")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	raw, err := cmd.Output()
	return string(raw), err
}
