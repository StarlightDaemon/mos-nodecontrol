package dockercheck

import (
	"context"
	"slices"
	"strings"
)

// Project only the facts needed to find reverse namespace and storage
// users. A stopped child is relevant too. A parent restart or recreation
// can cause a watchdog to launch it again.
const dependencyFormat = `{"id":{{json .Id}},"network":{{json .HostConfig.NetworkMode}},"pid":{{json (index .HostConfig "PidMode")}},"ipc":{{json (index .HostConfig "IpcMode")}},"links":{{json (index .HostConfig "Links")}},"from":{{json (index .HostConfig "VolumesFrom")}},"paths":[{{range $i,$m := .Mounts}}{{if $i}},{{end}}{{json $m.Source}}{{end}}]}`

type consumer struct {
	ID, Network, PID, IPC string
	Links, From, Paths    []string
}

func refers(value string, c running) bool {
	value = strings.TrimPrefix(value, "container:")
	value, _, _ = strings.Cut(value, ":")
	value = strings.TrimPrefix(value, "/")
	return value != "" && (value == strings.TrimPrefix(c.Name, "/") || strings.HasPrefix(c.ID, value))
}

type dependencies struct {
	shared, storage, incomplete bool
}

func (d *dependencies) check(other consumer, c running) {
	for _, mode := range []string{other.PID, other.IPC, other.Network} {
		if strings.HasPrefix(mode, "container:") && refers(mode, c) {
			d.shared = true
		}
	}
	for _, value := range other.Links {
		if refers(value, c) {
			d.shared = true
		}
	}
	for _, value := range other.From {
		if refers(value, c) {
			d.storage = true
		}
	}
	for _, path := range other.Paths {
		if path != "/" && !cleanPath(path) {
			d.incomplete = true
			continue
		}
		for _, m := range c.Mounts {
			if overlaps(m.Source, path) {
				d.storage = true
			}
		}
	}
}

func (p Probe) ids(ctx context.Context, current string) ([]string, bool) {
	text, err := p.read(ctx, "container", "ls", "--all", "--no-trunc", "--quiet")
	ids := strings.Split(text, "\n")
	if err != nil || len(ids) > 128 || !slices.Contains(ids, current) {
		return nil, false
	}
	slices.Sort(ids)
	for i, id := range ids {
		if !fullID.MatchString(id) || i > 0 && id == ids[i-1] {
			return nil, false
		}
	}
	return ids, true
}

func (p Probe) dependents(ctx context.Context, c running) dependencies {
	var found dependencies
	for _, m := range c.Mounts {
		if !cleanPath(m.Source) {
			found.incomplete = true
		}
	}
	ids, ok := p.ids(ctx, c.ID)
	if !ok {
		return dependencies{incomplete: true}
	}
	rest := []string{}
	for _, id := range ids {
		if id != c.ID {
			rest = append(rest, id)
		}
	}
	if len(rest) > 0 {
		text, err := p.read(ctx, append([]string{"container", "inspect", "--format", dependencyFormat}, rest...)...)
		rows := strings.Split(text, "\n")
		if err != nil || len(rows) != len(rest) {
			return dependencies{incomplete: true}
		}
		for i, row := range rows {
			var other consumer
			if !decode([]byte(row), &other) || other.ID != rest[i] || other.Network == "" || len(other.Paths) > 256 || other.Paths == nil {
				found.incomplete = true
				continue
			}
			found.check(other, c)
		}
	}
	after, ok := p.ids(ctx, c.ID)
	if !ok || !slices.Equal(ids, after) {
		found.incomplete = true
	}
	return found
}
