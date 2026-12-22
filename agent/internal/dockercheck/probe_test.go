package dockercheck

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

type example struct {
	p                                                 Probe
	calls                                             map[string]int
	saved, table, actual, images, ids, other, changes string
	id, second, ref                                   string
}

func format(t *testing.T, pattern, text string) string {
	t.Helper()
	var input any
	if err := json.Unmarshal([]byte(text), &input); err != nil {
		t.Fatal(err)
	}
	f := template.FuncMap{"json": func(v any) string { raw, _ := json.Marshal(v); return string(raw) }}
	tpl, err := template.New("local").Option("missingkey=error").Funcs(f).Parse(pattern)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err = tpl.Execute(&out, input); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func sample(t *testing.T) *example {
	t.Helper()
	return sampleWithLayers(t, false, nil)
}

func sampleWithLayers(t *testing.T, readonly bool, driver any) *example {
	t.Helper()
	return sampleWithState(t, readonly, driver, exitedState())
}

func exitedState() map[string]any {
	return map[string]any{"Status": "exited", "StartedAt": "2026-01-01T00:00:00Z", "FinishedAt": "2026-01-01T00:00:01Z",
		"Running": false, "Paused": false, "Restarting": false, "Dead": false, "Pid": 0, "OOMKilled": false, "Error": "", "ExitCode": 0}
}

func sampleWithState(t *testing.T, readonly bool, driver any, state map[string]any) *example {
	t.Helper()
	c := &example{calls: map[string]int{}, id: strings.Repeat("1", 64), second: strings.Repeat("2", 64)}
	image := "sha256:" + strings.Repeat("b", 64)
	digest := "sha256:" + strings.Repeat("c", 64)
	c.ref = "example/repository@" + digest
	replace := strings.NewReplacer("IMAGE", image, "DIGEST", digest, "REFERENCE", c.ref, "IDENTITY", c.id)
	c.saved = replace.Replace(`{"name":"sample","repo":"REFERENCE","no_autoupdate":true,"network":"bridge","ports":[{"host":"4000","container":80}],"paths":[{"host":"/mnt/example/services/private-marker","container":"/data","mode":"rw"}]}`)
	c.table = replace.Replace(`[{"name":"sample","repo":"REFERENCE","autostart":false,"local":"DIGEST"}]`)
	c.ids = c.id + "\n" + c.second + "\n"
	c.images = format(t, imageFormat, replace.Replace(`{"Id":"IMAGE","RepoDigests":["REFERENCE"]}`))
	rawDriver, err := json.Marshal(driver)
	if err != nil {
		t.Fatal(err)
	}
	rawState, err := json.Marshal(state)
	checked(t, err)
	c.actual = format(t, inspectFormat, replace.Replace(`{
 "GraphDriver":`+string(rawDriver)+`,
 "Id":"IDENTITY","Name":"/sample","Image":"IMAGE",
 "State":`+string(rawState)+`,
 "Config":{"Labels":{"mos.backend":"docker","mos.no_autoupdate":"true","custom":"private-marker"},"Image":"REFERENCE","Env":["HIDDEN=private-marker"],"Cmd":["private-marker"]},
 "HostConfig":{"ReadonlyRootfs":`+strconv.FormatBool(readonly)+`,"Privileged":false,"RestartPolicy":{"Name":"no"},"NetworkMode":"bridge","IpcMode":"private","PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"4000"}]}},
 "NetworkSettings":{"Networks":{"bridge":{}}},
 "Mounts":[{"Type":"bind","Propagation":"rprivate","Source":"/mnt/example/services/private-marker","Destination":"/data","RW":true}]
 }`))
	c.other = format(t, dependencyFormat, `{"Id":"`+c.second+`","HostConfig":{"NetworkMode":"none"},"Mounts":[{"Source":"/mnt/example/services/different"}]}`)
	c.p = Probe{
		binds: func(context.Context, string, []string) mos.BindStorage { return mos.BindStorage{} },
		Run: func(ctx context.Context, args ...string) (string, error) {
			if _, ok := ctx.Deadline(); !ok || len(args) < 4 || !slices.Equal(args[:2], []string{"--config=/nonexistent", "--host=unix:///run/docker.sock"}) {
				t.Fatal("unbounded command or wrong socket")
			}
			q := args[2:]
			accept := func(key, result string) (string, error) { c.calls[key]++; return result, nil }
			switch {
			case slices.Equal(q, []string{"container", "inspect", "--format", inspectFormat, "sample"}):
				return accept("target", c.actual)
			case slices.Equal(q, []string{"container", "ls", "--all", "--no-trunc", "--quiet"}):
				return accept("list", c.ids)
			case slices.Equal(q, []string{"container", "inspect", "--format", dependencyFormat, c.second}):
				return accept("other", c.other)
			case slices.Equal(q, []string{"image", "inspect", "--format", imageFormat, image}):
				return accept("image", c.images)
			case slices.Equal(q, []string{"container", "diff", c.id}):
				return accept("diff", c.changes)
			default:
				t.Fatal("unexpected or nonlocal command")
			}
			return "", ErrUnavailable
		},
		Read: func(path string) ([]byte, error) {
			switch path {
			case index:
				return []byte(c.table), nil
			case templates + "sample.json":
				return []byte(c.saved), nil
			default:
				t.Fatal("unexpected file")
			}
			return nil, ErrUnavailable
		},
	}
	return c
}

func (c *example) report(t *testing.T) map[string]string {
	t.Helper()
	r, err := c.p.Compare(t.Context(), "sample")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	for _, s := range []string{c.id, c.second, c.ref, "private-marker", "/mnt/", "/data", "4000", "HIDDEN", "sample", "sha256:"} {
		if strings.Contains(string(b), s) {
			t.Fatal("private data in report:", s)
		}
	}
	states := map[string]string{}
	for _, f := range r.Checks {
		if states[f.Subject] != "" || f.Detail == "" || !slices.Contains([]string{"observed", "blocked", "unverified", "unknown"}, f.Status) {
			t.Fatal("bad finding")
		}
		states[f.Subject] = f.Status
	}
	if states["Start protection"] != "blocked" {
		t.Fatal("movement enabled")
	}
	return states
}

func TestLocalDockerReport(t *testing.T) {
	c := sample(t)
	states := c.report(t)
	for _, field := range []string{"MOS template", "Image", "Automatic updates", "Network", "Published ports", "Storage", "Host dependencies", "Docker restart", "MOS startup", "Other containers", "Writable layer"} {
		if states[field] != "observed" {
			t.Fatal("missing observation", field, states)
		}
	}
	if c.calls["target"] != 2 || c.calls["list"] != 2 || c.calls["other"] != 1 || c.calls["diff"] != 1 || c.calls["image"] != 1 {
		t.Fatal("checks", c.calls)
	}
}

func TestUnknownDockerStateDoesNotAssumeEmpty(t *testing.T) {
	c := sample(t)
	run := c.p.Run
	c.p.Run = func(ctx context.Context, args ...string) (string, error) {
		if args[3] == "diff" || args[3] == "ls" {
			return "private-marker", errors.New("private-marker")
		}
		return run(ctx, args...)
	}
	c.table = "null"
	states := c.report(t)
	for _, key := range []string{"Writable layer", "Other containers", "MOS startup"} {
		if states[key] != "unknown" {
			t.Fatal(key, states)
		}
	}
}

func TestDockerPrivacyBeforeAndAfterRead(t *testing.T) {
	for _, test := range []string{"malformed", "state", "template", "index", "compose", "identity", "oversize", "timeout"} {
		t.Run(test, func(t *testing.T) {
			c := sample(t)
			run, read := c.p.Run, c.p.Read
			c.p.Run = func(ctx context.Context, args ...string) (string, error) {
				s, e := run(ctx, args...)
				if args[len(args)-1] == "sample" && c.calls["target"] == 2 {
					switch test {
					case "malformed":
						return "private-marker", errors.New("private-marker")
					case "identity":
						s = strings.Replace(s, c.id, c.second, 1)
					case "state":
						s = strings.Replace(s, "exited", "running", 1)
					case "oversize":
						s = strings.Repeat("x", limit+1)
					case "compose":
						s = strings.ReplaceAll(s, `"compose":false`, `"compose":true`)
					}
				}
				return s, e
			}
			c.p.Read = func(path string) ([]byte, error) {
				b, e := read(path)
				if c.calls["target"] == 2 && (test == "template" && path != index || test == "index" && path == index) {
					b = append(b, ' ')
				}
				return b, e
			}
			ctx := t.Context()
			if test == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Hour))
				defer cancel()
			}
			if r, err := c.p.Compare(ctx, "sample"); err != ErrUnavailable || len(r.Checks) != 0 {
				t.Fatal("stale or untrusted report accepted")
			}
		})
	}
}

func TestInvalidDockerNamesNeverTouchHost(t *testing.T) {
	p := Probe{
		Run:  func(context.Context, ...string) (string, error) { t.Fatal("unexpected command"); return "", nil },
		Read: func(string) ([]byte, error) { t.Fatal("unexpected file"); return nil, nil },
	}
	for _, name := range []string{"", "--all", "../sample", "bad$name", "sample\n", "name with space", strings.Repeat("q", 129)} {
		if _, err := p.Compare(t.Context(), name); err == nil {
			t.Fatal("unsafe name")
		}
		if _, err := p.localFile(templates + name + ".json"); err == nil {
			t.Fatal("unsafe file")
		}
	}
	var out output
	if _, err := out.Write(make([]byte, limit+1)); err == nil || out.b.Len() != 0 {
		t.Fatal("unbounded output")
	}
}
