package dockercheck

import (
	"bytes"
	"context"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

type Finding struct {
	Subject string `json:"subject"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}
type Report struct {
	State  string    `json:"state"`
	Mounts int       `json:"mounts"`
	Ports  int       `json:"ports"`
	Checks []Finding `json:"checks"`
}

func (r *Report) record(subject, status, detail string) {
	r.Checks = append(r.Checks, Finding{subject, status, detail})
}
func (r *Report) compare(subject string, ok bool, yes, no string) {
	if ok {
		r.record(subject, "observed", yes)
	} else {
		r.record(subject, "blocked", no)
	}
}

// Compare is a bounded local administrator read. The report is deliberately
// made of fixed messages and counts. Never send the source documents,
// command output or local dependency graph to a peer or a task log.
func (p Probe) Compare(parent context.Context, name string) (Report, error) {
	return p.compare(parent, name, overlayStore{root: "/var/lib/docker", marker: "trusted.overlay.uuid"})
}

func (p Probe) compare(parent context.Context, name string, layers overlayStore) (Report, error) {
	if !namePattern.MatchString(name) {
		return Report{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	c, err := p.inspect(ctx, name)
	if err != nil {
		return Report{}, ErrUnavailable
	}
	templatePath := templates + name + ".json"
	saved, ts := p.localFile(templatePath)
	table, bs := p.localFile(index)
	d, defined := parseDefinition(saved, name)
	boot, indexed := parseBoot(table, name)

	r := Report{Mounts: len(c.Mounts), Ports: len(c.Ports), State: "unknown"}
	var defaults *execution
	var first mos.BindStorage
	var pool string
	var paths []string
	switch c.Status {
	case "running":
		r.State = "running"
	case "exited":
		r.exit(c)
	case "created":
		r.State = "stopped"
		r.record("Last exit", "unverified", "This container has not run. No previous exit can be verified.")
	default:
		r.record("Runtime", "blocked", "Wait for the current Docker operation to finish and verify the container state.")
	}
	r.compare("MOS template", defined && *c.Managed,
		"The local MOS template and Docker backend label were found.",
		"Could not match a saved MOS template to this standalone container.")
	if !defined || !*c.Managed {
		r.record("Configuration", "unknown", "Check the image, network, ports, devices and persistent storage against the MOS definition.")
	} else {
		var matched bool
		defaults, matched = p.imageDefaults(ctx, c, d.Repo)
		r.compare("Image", matched,
			"The local image ID and pinned repository digest match the template.",
			"Pin an exact repository digest and verify the selected container uses that local image.")
		r.compare("Automatic updates", d.NoUpdate && c.Updates == strconv.FormatBool(d.NoUpdate),
			"Automatic updates are disabled in the template and the container label.",
			"Automatic updates or mismatched update settings could recreate the container.")
		r.compare("Network", (d.Network == "bridge" || d.Network == "none") && d.Network == c.Network && d.IP == "" && c.Networks == 1,
			"The declared network mode matches the container. Check connectivity separately.",
			"Review custom addressing, shared namespaces, additional networks or a network mismatch.")
		r.compare("Published ports", samePorts(d, c),
			"The declared host ports agree with Docker. Check destination availability separately.",
			"Review the host addresses, ports and protocols in Docker and MOS.")
		if len(c.Mounts) == 0 && len(d.Paths) == 0 {
			r.record("Storage", "unverified", "No persistent mount was declared or found. Check where the application stores data.")
		} else {
			binds := sameBinds(d, c)
			r.compare("Storage", binds,
				"Declared bind paths and read or write access match. Verify application ownership separately.",
				"Check bind mappings, propagation and access. Volumes and unclassified storage need separate verification.")
			if binds {
				pool, paths = bindPool(c.Mounts)
				if pool != "" {
					first = p.storage(ctx, pool, paths)
				}
				r.storage(pool, first.Protection())
			}
		}
		r.compare("Host dependencies", !d.Privileged && !*c.Attached && len(d.Devices) == 0 && len(d.GPUs) == 0 && d.CPU == "" &&
			d.Extra == "" && d.Post == "" && (c.IPC == "private" || c.IPC == ""),
			"No declared hardware, custom arguments or selected host attachments were found.",
			"Review privilege, device, namespace, resource or custom command dependencies.")
		if len(d.Variables) > 0 || len(d.Labels) > 0 {
			r.record("Private settings", "blocked", "Template variables or custom labels require separate review. Their values are hidden.")
		}
	}
	r.compare("Docker restart", c.Restart == "no",
		"Docker automatic restart is disabled.", "Disable and verify the Docker restart policy before planning a transfer.")
	if !indexed || !defined || boot.Repo != d.Repo {
		r.record("MOS startup", "unknown", "Could not match the MOS boot entry to the saved image. Review automatic startup.")
	} else {
		r.compare("MOS startup", !*boot.Autostart,
			"MOS automatic startup is disabled.", "MOS may start this container at boot.")
		if digest := pinnedDigest(d.Repo); digest != "" && boot.Local != digest {
			r.record("MOS image", "blocked", "The image in the MOS startup record differs from the pinned digest.")
		}
	}
	others := p.dependents(ctx, c)
	if others.shared {
		r.record("Container links", "blocked", "Another container links to this one or uses its network, process or IPC namespace. Check stopped containers and watchdog dependencies.")
	}
	if others.storage {
		r.record("Shared storage", "blocked", "Another container inherits volumes or uses an overlapping path. Check both containers before transferring any data.")
	}
	if others.incomplete {
		r.record("Other containers", "unknown", "Could not check the entire local container list. Review shared storage and namespace dependencies.")
	} else if !others.shared && !others.storage {
		r.record("Other containers", "observed", "No listed container referenced the same paths or depended on this container's namespaces. Verify mount identity separately.")
	}
	var evidence []layerIdentity
	diff, e := p.read(ctx, "container", "diff", c.ID)
	if e != nil {
		r.record("Writable layer", "unknown", "Could not check changes outside mounted storage.")
	} else if onlyMountAdditions(diff, c.Mounts) {
		if defined && *c.Managed && sameBinds(d, c) && c.Status == "exited" && c.Exit != nil && c.Restart == "no" {
			evidence = layers.emptyMounts(ctx, c, diff)
		}
		r.compare("Writable layer", len(evidence) > 0,
			"Only empty mount directories were present in the stopped container's writable layer. The reported image layers had no entries at those paths.",
			"Docker reports only additions at mount destinations. Could not confirm empty directories across the recorded layers. Treat the hidden paths as possible application data.")
	} else {
		r.compare("Writable layer", diff == "", "Docker reported no writable-layer changes. Check again after stopping.",
			"Docker reports changes outside mounted storage. Account for these files before a move.")
	}
	r.execution(defaults, c.Execution)
	r.record("Start protection", "blocked", "Standalone Docker moves are disabled. Native starts, MOS recreation and watchdog recovery must be prevented on a retained source.")

	if len(evidence) > 0 {
		again, err := p.read(ctx, "container", "diff", c.ID)
		if err != nil || again != diff {
			return Report{}, ErrUnavailable
		}
		after := layers.emptyMounts(ctx, c, diff)
		if !sameAcrossDiff(evidence, after) {
			return Report{}, ErrUnavailable
		}
		evidence = after
	}
	now, err := p.inspect(ctx, name)
	current, te := p.localFile(templatePath)
	latest, be := p.localFile(index)
	if pool != "" && first != p.storage(ctx, pool, paths) {
		return Report{}, ErrUnavailable
	}
	if len(evidence) > 0 && !reflect.DeepEqual(evidence, layers.emptyMounts(ctx, c, diff)) {
		return Report{}, ErrUnavailable
	}
	if err != nil || !reflect.DeepEqual(now, c) || !bytes.Equal(saved, current) || !bytes.Equal(table, latest) || (te != nil) != (ts != nil) || (be != nil) != (bs != nil) || ctx.Err() != nil {
		return Report{}, ErrUnavailable
	}
	return r, nil
}

// A stopped process and a successful application run are different facts.
// Even a zero exit code says nothing about the contents of a bind mount.
func (r *Report) exit(c running) {
	x := c.Exit
	if x == nil {
		r.record("Runtime", "blocked", "Docker did not confirm an inactive process. Refresh the container state before relying on this check.")
		return
	}
	r.State = "stopped"
	start, startErr := time.Parse(time.RFC3339Nano, c.Start)
	end, endErr := time.Parse(time.RFC3339Nano, c.End)
	switch {
	case x.OOM != nil && *x.OOM:
		r.record("Last exit", "blocked", "Docker reports an out-of-memory kill. Check memory limits and application data.")
	case !x.NoError:
		r.record("Last exit", "blocked", "Docker could not confirm an error-free stop. Check the local container history.")
	case x.Code != nil && *x.Code != 0:
		r.record("Last exit", "blocked", "The last process returned a nonzero exit code. Check the shutdown and application data.")
	case x.OOM == nil || x.Code == nil || startErr != nil || endErr != nil || start.IsZero() || end.Before(start):
		r.record("Last exit", "unknown", "Could not verify the last run and exit. Check the local container history.")
	default:
		r.record("Last exit", "observed", "Docker reported a zero exit code without a runtime error or out-of-memory kill. Verify application data separately.")
	}
}

// The CLI lists changed path names, without telling us the object type
// or what the mount hides. A matching path is a hint, never clearance.
func onlyMountAdditions(diff string, mounts []mount) bool {
	if diff == "" || len(mounts) == 0 || strings.Count(diff, "\n") >= len(mounts) {
		return false
	}
	destinations := make(map[string]bool, len(mounts))
	for _, m := range mounts {
		if !cleanPath(m.Destination) || destinations[m.Destination] {
			return false
		}
		destinations[m.Destination] = true
	}
	for _, line := range strings.Split(diff, "\n") {
		name, added := strings.CutPrefix(line, "A ")
		if !added || !destinations[name] {
			return false
		}
		delete(destinations, name)
	}
	return true
}
