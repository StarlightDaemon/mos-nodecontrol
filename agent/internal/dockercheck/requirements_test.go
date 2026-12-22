package dockercheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestDockerSourceDisagreements(t *testing.T) {
	for _, tc := range []struct {
		name, field, status string
		change              func(*example)
	}{
		{"tag", "Image", "blocked", func(c *example) { c.saved = strings.ReplaceAll(c.saved, c.ref, "example/repository:latest") }},
		{"unrelated digest", "Image", "blocked", func(c *example) { c.images = strings.ReplaceAll(c.images, "repository@", "another@") }},
		{"unrelated image", "Image", "blocked", func(c *example) {
			c.images = strings.ReplaceAll(c.images, strings.Repeat("b", 64), strings.Repeat("d", 64))
		}},
		{"startup digest", "MOS image", "blocked", func(c *example) { c.table = strings.Replace(c.table, `"local":"sha256:`, `"local":"sha256:0`, 1) }},
		{"autostart", "MOS startup", "blocked", func(c *example) { c.table = strings.Replace(c.table, "false", "true", 1) }},
		{"multiple boot entries", "MOS startup", "unknown", func(c *example) { c.table = strings.TrimSuffix(c.table, "]") + "," + c.table[1:] }},
		{"automatic update", "Automatic updates", "blocked", func(c *example) { c.actual = strings.Replace(c.actual, `"updates":"true"`, `"updates":"false"`, 1) }},
		{"restart", "Docker restart", "blocked", func(c *example) { c.actual = strings.Replace(c.actual, `"no"`, `"always"`, 1) }},
		{"overwritten key", "MOS template", "blocked", func(c *example) { c.saved = `{"NAME":"sample",` + c.saved[1:] }},
		{"duplicate port field", "MOS template", "blocked", func(c *example) {
			c.saved = strings.Replace(c.saved, `"host":"4000"`, `"host":"4000","Host":"4000"`, 1)
		}},
		{"custom argument", "Host dependencies", "blocked", func(c *example) { c.saved = `{"extra_parameters":"private-marker",` + c.saved[1:] }},
		{"private fields", "Private settings", "blocked", func(c *example) { c.saved = `{"variables":[{"value":"private-marker"}],` + c.saved[1:] }},
		{"custom IP", "Network", "blocked", func(c *example) { c.saved = `{"custom_ip":"private-marker",` + c.saved[1:] }},
		{"host port binding", "Published ports", "blocked", func(c *example) { c.actual = strings.Replace(c.actual, `"HostIp":""`, `"HostIp":"private-marker"`, 1) }},
		{"port protocol", "Published ports", "blocked", func(c *example) {
			c.saved = strings.Replace(c.saved, `"container":80`, `"container":80,"protocol":"udp"`, 1)
		}},
		{"mount permissions", "Storage", "blocked", func(c *example) { c.saved = strings.Replace(c.saved, `"rw"`, `"ro"`, 1) }},
		{"volume", "Storage", "blocked", func(c *example) { c.actual = strings.Replace(c.actual, `"bind"`, `"volume"`, 1) }},
		{"rewrite", "Storage", "blocked", func(c *example) { c.saved = strings.Replace(c.saved, "services/", "appdata/", 1) }},
		{"unclassified changes", "Writable layer", "blocked", func(c *example) { c.changes = "A /private-marker" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := sample(t)
			tc.change(c)
			if got := c.report(t)[tc.field]; got != tc.status {
				t.Fatalf("%s got %q, want %q", tc.field, got, tc.status)
			}
		})
	}
}

func TestDockerMountAdditionsRemainBlocked(t *testing.T) {
	for _, diff := range []string{"A /data", "A /data\nA /data", "C /data", "D /data", "A /data/file", "A /data\nA /other"} {
		c := sample(t)
		c.changes = diff
		r, err := c.p.Compare(t.Context(), "sample")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range r.Checks {
			if f.Subject == "Writable layer" {
				found = true
				if f.Status != "blocked" || strings.Contains(f.Detail, "/data") ||
					strings.Contains(f.Detail, "mount destinations") != (diff == "A /data") {
					t.Fatal("misclassified writable layer", f)
				}
			}
		}
		if !found {
			t.Fatal("missing writable-layer check")
		}
	}
}

func TestDockerReverseDependencies(t *testing.T) {
	for _, tc := range []struct{ field, value, subject string }{
		{"network", `"container:sample"`, "Container links"},
		{"pid", `"container:111111111111"`, "Container links"},
		{"ipc", `"container:sample"`, "Container links"},
		{"links", `["/sample:/target/alias"]`, "Container links"},
		{"from", `["sample:ro"]`, "Shared storage"},
		{"paths", `["/mnt/example/services"]`, "Shared storage"},
		{"paths", `["/mnt/example/services/private-marker/sub"]`, "Shared storage"},
		{"paths", `["/"]`, "Shared storage"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			c := sample(t)
			var row map[string]json.RawMessage
			if json.Unmarshal([]byte(c.other), &row) != nil {
				t.Fatal("fixture")
			}
			row[tc.field] = json.RawMessage(tc.value)
			b, _ := json.Marshal(row)
			c.other = string(b)
			states := c.report(t)
			if states[tc.subject] != "blocked" || states["Other containers"] == "observed" {
				t.Fatal("missed dependency", states)
			}
		})
	}
	c := sample(t)
	c.other = strings.Replace(c.other, "different", "private-marker-sibling", 1)
	if c.report(t)["Other containers"] != "observed" {
		t.Fatal("unrelated sibling was blocked")
	}
}

func TestDockerIncompleteDependencyInventory(t *testing.T) {
	for _, why := range []string{"changed", "duplicate", "missing", "too many", "different container", "empty path", "network unknown"} {
		t.Run(why, func(t *testing.T) {
			c := sample(t)
			switch why {
			case "changed":
				run := c.p.Run
				c.p.Run = func(ctx context.Context, args ...string) (string, error) {
					raw, err := run(ctx, args...)
					if args[3] == "ls" && c.calls["list"] == 2 {
						raw = c.id
					}
					return raw, err
				}
			case "duplicate":
				c.ids += c.id
			case "missing":
				c.ids = c.second
			case "too many":
				c.ids += strings.Repeat(c.second+"\n", 128)
			case "different container":
				c.other = strings.Replace(c.other, c.second, c.id, 1)
			case "empty path":
				c.other = strings.Replace(c.other, "/mnt/example/services/different", "", 1)
			case "network unknown":
				c.other = strings.Replace(c.other, `"none"`, `""`, 1)
			}
			if c.report(t)["Other containers"] != "unknown" {
				t.Fatal("partial inventory reported as checked")
			}
		})
	}
}

func TestDockerRejectsEvenEmptyComposeMarkers(t *testing.T) {
	for _, key := range []string{"com.docker.compose.project", "com.docker.compose.service", "mos.stack.name"} {
		raw := format(t, inspectFormat, `{"Id":"id","Name":"/sample","Image":"image","State":{"Status":"exited","StartedAt":"before","FinishedAt":"now"},"Config":{"Labels":{"mos.backend":"docker","`+key+`":""},"Image":"image"},"HostConfig":{"RestartPolicy":{"Name":"no"},"NetworkMode":"bridge","Privileged":false,"IpcMode":"private","PortBindings":{}},"NetworkSettings":{"Networks":{}},"Mounts":[]}`)
		var out running
		if !decode([]byte(raw), &out) || out.Compose == nil || !*out.Compose {
			t.Fatal("missed stack label", key)
		}
	}
}
