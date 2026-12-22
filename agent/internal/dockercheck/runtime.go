package dockercheck

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// Never request environment values, commands, health logs, inspect
// errors, registry credentials, arbitrary labels or host configuration.
// The native paths below stay private to this process.
// Only report an exit when all process-state flags agree. Reduce runtime
// errors to a flag inside the CLI. Never return the error text or PID.
const exitFormat = `{{if eq .State.Status "exited"}}{{with .State}}` +
	`{{if and (eq (json (index . "Running")) "false") (eq (json (index . "Paused")) "false") (eq (json (index . "Restarting")) "false") (eq (json (index . "Dead")) "false") (eq (json (index . "Pid")) "0")}}` +
	`"exit":{"code":{{json (index . "ExitCode")}},"oom":{{json (index . "OOMKilled")}},"noError":{{eq (index . "Error") ""}}},{{end}}{{end}}{{end}}`

// Compare counts and presence only. Never render the contents of these
// fields, even in command output meant only for this process.
const executionFormat = `{{with index . "Config"}},"execution":{` +
	`"env":{{with index . "Env"}}{{len .}}{{else}}0{{end}},` +
	`"args":{{with index . "Cmd"}}{{len .}}{{else}}0{{end}},` +
	`"entry":{{with index . "Entrypoint"}}{{len .}}{{else}}0{{end}},` +
	`"user":{{if index . "User"}}true{{else}}false{{end}},` +
	`"directory":{{if index . "WorkingDir"}}true{{else}}false{{end}},` +
	`"health":{{if index . "Healthcheck"}}true{{else}}false{{end}}}{{end}}`

const inspectFormat = `{"id":{{json .Id}},"name":{{json .Name}},"status":{{json .State.Status}},"start":{{json .State.StartedAt}},"end":{{json .State.FinishedAt}},` + exitFormat +
	`"image":{{json .Image}},"reference":{{json .Config.Image}},` +
	`"managed":{{if eq (index .Config.Labels "mos.backend") "docker"}}true{{else}}false{{end}},` +
	`"compose":{{ $compose := false }}{{range $key, $_ := .Config.Labels}}{{if or (eq $key "com.docker.compose.project") (eq $key "com.docker.compose.service") (eq $key "mos.stack.name")}}{{$compose = true}}{{end}}{{end}}{{json $compose}},` +
	`"updates":{{json (index .Config.Labels "mos.no_autoupdate")}},"restart":{{json .HostConfig.RestartPolicy.Name}},` +
	`"network":{{json .HostConfig.NetworkMode}},"networks":{{len .NetworkSettings.Networks}},` +
	`"mounts":{{json .Mounts}},"ports":{{json .HostConfig.PortBindings}},` +
	`"attached":{{if or .HostConfig.Privileged (index .HostConfig "Devices") (index .HostConfig "DeviceRequests") (index .HostConfig "CapAdd") (index .HostConfig "Links") (index .HostConfig "VolumesFrom") (index .HostConfig "SecurityOpt") (index .HostConfig "PidMode") (index .HostConfig "CpusetCpus") (index .HostConfig "AutoRemove") (index .HostConfig "Tmpfs") (index .HostConfig "GroupAdd") (index .HostConfig "Sysctls") (index .HostConfig "ExtraHosts") (index .HostConfig "Dns") (index .HostConfig "PublishAllPorts")}}true{{else}}false{{end}},` +
	`"ipc":{{json .HostConfig.IpcMode}}` + executionFormat +
	`{{if and (eq (json (index .HostConfig "ReadonlyRootfs")) "true") (eq .State.Status "exited")}}{{with index . "GraphDriver"}}{{if eq (index . "Name") "overlay2"}}` +
	`{{with index . "Data"}},"layers":{"upper":{{json (index . "UpperDir")}},"lower":{{json (index . "LowerDir")}}}{{end}}{{end}}{{end}}{{end}}}`

const imageFormat = `{"id":{{json .Id}},"digests":{{json .RepoDigests}}` + executionFormat + `}`

type execution struct {
	Env, Args, Entry        uint32
	User, Directory, Health bool
}

// Zero and false are valid observations. Missing fields are not.
func (e *execution) UnmarshalJSON(data []byte) error {
	var fields struct {
		Env, Args, Entry        *uint32
		User, Directory, Health *bool
	}
	if json.Unmarshal(data, &fields) != nil || fields.Env == nil || fields.Args == nil || fields.Entry == nil ||
		fields.User == nil || fields.Directory == nil || fields.Health == nil {
		return ErrUnavailable
	}
	*e = execution{*fields.Env, *fields.Args, *fields.Entry, *fields.User, *fields.Directory, *fields.Health}
	return nil
}

type mount struct {
	Type, Name, Source, Destination, Driver, Propagation string
	RW                                                   bool
}
type binding struct{ HostIP, HostPort string }
type exitStatus struct {
	Code    *int
	OOM     *bool
	NoError bool
}
type running struct {
	ID, Name, Status, Start, End, Image, Reference, Updates string
	Restart, Network, IPC                                   string
	Networks                                                int
	Managed, Compose, Attached                              *bool
	Mounts                                                  []mount
	Exit                                                    *exitStatus
	Execution                                               *execution
	Layers                                                  *overlayPaths
	Ports                                                   map[string][]binding
}

func (p Probe) inspect(ctx context.Context, name string) (running, error) {
	text, err := p.read(ctx, "container", "inspect", "--format", inspectFormat, name)
	var c running
	if err != nil || !decode([]byte(text), &c) || !fullID.MatchString(c.ID) || c.Name != "/"+name || !imageID.MatchString(c.Image) ||
		c.Reference == "" || c.Status == "" || c.Start == "" || c.End == "" || c.Managed == nil || c.Compose == nil || c.Attached == nil ||
		c.Networks < 0 || len(c.Mounts) > 32 || len(c.Ports) > 64 || *c.Compose {
		return running{}, ErrUnavailable
	}
	return c, nil
}

func (p Probe) imageDefaults(ctx context.Context, c running, ref string) (*execution, bool) {
	if c.Reference != ref || pinnedDigest(ref) == "" {
		return nil, false
	}
	text, err := p.read(ctx, "image", "inspect", "--format", imageFormat, c.Image)
	var image struct {
		ID        string
		Digests   []string
		Execution *execution
	}
	if err != nil || !decode([]byte(text), &image) || image.ID != c.Image || len(image.Digests) > 256 || !slices.Contains(image.Digests, ref) {
		return nil, false
	}
	return image.Execution, true
}

func samePorts(d definition, c running) bool {
	if len(d.Ports) != len(c.Ports) {
		return false
	}
	seen := map[string]bool{}
	hostUsed := map[string]bool{}
	for _, port := range d.Ports {
		proto := port.Protocol
		if proto == "" {
			proto = "tcp"
		}
		host, guest := portValue(port.Host), portValue(port.Container)
		if (proto != "tcp" && proto != "udp") || host == "" || guest == "" {
			return false
		}
		key := guest + "/" + proto
		socket := host + "/" + proto
		b := c.Ports[key]
		if seen[key] || hostUsed[socket] || len(b) != 1 || b[0].HostPort != host || b[0].HostIP != "" {
			return false
		}
		seen[key], hostUsed[socket] = true, true
	}
	return true
}

// The first supported storage shape is a dedicated bind inside a pool.
// Matching names alone cannot prove a mount or its access controls.
func sameBinds(d definition, c running) bool {
	if len(d.Paths) == 0 || len(c.Mounts) != len(d.Paths) {
		return false
	}
	targets := map[string]mount{}
	for _, m := range c.Mounts {
		if m.Type != "bind" || m.Driver != "" || m.Name != "" || m.Propagation != "rprivate" ||
			!cleanPath(m.Source) || !cleanPath(m.Destination) || !strings.HasPrefix(m.Source, "/mnt/") || strings.Count(m.Source, "/") < 4 {
			return false
		}
		for _, other := range targets {
			if overlaps(m.Source, other.Source) || overlaps(m.Destination, other.Destination) {
				return false
			}
		}
		targets[m.Destination] = m
	}
	for _, mapping := range d.Paths {
		m, ok := targets[mapping.Container]
		if !ok || m.Source != mapping.Host {
			return false
		}
		switch mapping.Mode {
		case "rw", "":
			if !m.RW {
				return false
			}
		case "ro":
			if m.RW {
				return false
			}
		default:
			return false
		}
		delete(targets, mapping.Container)
	}
	return len(targets) == 0
}

// Equal counts never prove equality of the underlying values. An override
// can change a command or a secret without changing a single count.
func (r *Report) execution(image, container *execution) {
	switch {
	case image == nil || container == nil:
		r.record("Execution settings", "unknown", "Could not compare the pinned image defaults with the container. Verify startup settings privately.")
	case *image != *container:
		r.record("Execution settings", "blocked", "The container differs from the pinned image in its startup arguments, environment count, user, working directory or health check. Verify overrides privately.")
	default:
		r.record("Execution settings", "unverified", "Startup option counts and presence agree. Their contents were not collected. Verify the actual settings privately.")
	}
}
