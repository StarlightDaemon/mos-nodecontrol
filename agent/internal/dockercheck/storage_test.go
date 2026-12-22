package dockercheck

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

func TestDockerExecutionFacts(t *testing.T) {
	for _, text := range []string{
		`{}`,
		`{"env":0,"args":0,"entry":0,"user":false,"health":false}`,
		`{"env":null,"args":0,"entry":0,"user":false,"directory":false,"health":false}`,
		`{"env":0,"args":-1,"entry":0,"user":false,"directory":false,"health":false}`,
	} {
		if decode([]byte(text), new(execution)) {
			t.Fatal("incomplete execution counts")
		}
	}
	const config = `{"Config":{"Entrypoint":["private-program"],"Cmd":["private-argument","private-flag"],"Env":["private-key=private-value"],"User":"private-user","WorkingDir":"/private-directory","Healthcheck":{"Test":["private-test"]}}}`
	for _, pattern := range []string{executionFormat, imageFormat} {
		text := config
		if pattern == imageFormat {
			text = `{"Id":"test","RepoDigests":[],` + config[1:]
		}
		raw := format(t, pattern, text)
		if strings.Contains(raw, "private") {
			t.Fatal("rendered private execution value")
		}
		if pattern == executionFormat {
			raw = "{" + raw[1:] + "}"
		}
		var observed struct{ Execution *execution }
		if json.Unmarshal([]byte(raw), &observed) != nil || observed.Execution == nil || *observed.Execution != (execution{1, 2, 1, true, true, true}) {
			t.Fatal("missing counts")
		}
	}
	c := sample(t)
	if c.report(t)["Execution settings"] != "unknown" {
		t.Fatal("missing image config")
	}
	// Equal counts, even with completely different values, are inconclusive.
	image := "sha256:" + strings.Repeat("b", 64)
	configFor := func(fields string) string {
		raw, _ := json.Marshal(map[string]any{"Id": image, "RepoDigests": []string{c.ref}, "Config": json.RawMessage(fields)})
		result := format(t, imageFormat, string(raw))
		if strings.Contains(result, "private-marker") {
			t.Fatal("private value in command output")
		}
		return result
	}
	c.images = configFor(`{"Env":["private-marker=two"],"Cmd":["other"]}`)
	if c.report(t)["Execution settings"] != "unverified" {
		t.Fatal("equal lengths interpreted as equal values")
	}
	for _, cfg := range []string{
		`{"Env":[],"Cmd":["other"]}`, `{"Env":["private-marker"],"Cmd":[]}`,
		`{"Env":["private-marker"],"Cmd":["other"],"User":"private-marker"}`,
		`{"Env":["private-marker"],"Cmd":["other"],"Entrypoint":["private-marker"]}`,
		`{"Env":["private-marker"],"Cmd":["other"],"WorkingDir":"/private-marker"}`,
		`{"Env":["private-marker"],"Cmd":["other"],"Healthcheck":{"Test":["private-marker"]}}`,
	} {
		c.images = configFor(cfg)
		if c.report(t)["Execution settings"] != "blocked" {
			t.Fatal("override missed")
		}
	}
}

func TestDockerBindSelection(t *testing.T) {
	for _, paths := range [][]string{
		{"/mnt/a/apps/x", "/mnt/b/apps/y"},
		{"/mnt/a/apps"}, {"/mnt/a/.mos-nodecontrol/private"}, {"/mnt/a/apps/../x"}, {"/mnt//apps/x"},
		{"/mnt/../outside/x"}, {"/mnt/a/apps/x/"}, {"/other/a/apps/x"},
	} {
		var mounts []mount
		for _, path := range paths {
			mounts = append(mounts, mount{Source: path})
		}
		if pool, items := bindPool(mounts); pool != "" || items != nil {
			t.Fatal("selected invalid pool")
		}
	}
	for _, tc := range []struct {
		pool       string
		protection mos.Protection
		want       string
	}{
		{"", mos.UnknownProtection, "blocked"}, {"/mnt/example", mos.UnknownProtection, "unknown"},
		{"/mnt/example", mos.DirectDevice, "observed"}, {"/mnt/example", mos.ActiveLUKS2, "observed"},
	} {
		r := Report{}
		r.storage(tc.pool, tc.protection)
		if len(r.Checks) != 1 || r.Checks[0].Status != tc.want || strings.Contains(r.Checks[0].Detail, "/mnt/") {
			t.Fatal("unsafe backing report")
		}
	}
}

func TestDockerBindScope(t *testing.T) {
	for _, kind := range []string{"matched", "mismatch", "absent", "private", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			c := sample(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch kind {
			case "mismatch":
				c.saved = strings.Replace(c.saved, "private-marker", "different", 1)
			case "private":
				c.saved = strings.Replace(c.saved, "services/", ".mos-nodecontrol/", 1)
				c.actual = strings.Replace(c.actual, "services/", ".mos-nodecontrol/", 1)
			case "absent":
				c.p.Read = func(string) ([]byte, error) { return nil, errors.New("private-marker") }
			}
			calls := 0
			c.p.binds = func(ctx context.Context, pool string, paths []string) mos.BindStorage {
				calls++
				if pool != "/mnt/example" || !reflect.DeepEqual(paths, []string{"/mnt/example/services/private-marker"}) {
					t.Fatal("wrong storage read")
				}
				if kind == "cancelled" {
					cancel()
				}
				return mos.BindStorage{}
			}
			if kind == "cancelled" {
				if r, err := c.p.Compare(ctx, "sample"); err != ErrUnavailable || len(r.Checks) != 0 {
					t.Fatal("published partial result")
				}
				return
			}
			states := c.report(t)
			if kind == "matched" {
				if calls != 2 || states["Bind storage"] != "unknown" {
					t.Fatal("missing second check")
				}
			} else if calls != 0 {
				t.Fatal("read unauthorized backing")
			}
		})
	}
}
