package dockercheck

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestDockerLastExitIsIndependentOfStorage(t *testing.T) {
	for _, tc := range []struct {
		field string
		value any
		want  string
	}{
		{"ExitCode", 0, "observed"},
		{"ExitCode", 1, "blocked"},
		{"ExitCode", 137, "blocked"},
		{"ExitCode", nil, "unknown"},
		{"OOMKilled", true, "blocked"},
		{"OOMKilled", nil, "unknown"},
		{"Error", "private-runtime-diagnostic", "blocked"},
		{"Error", nil, "blocked"},
		{"StartedAt", "0001-01-01T00:00:00Z", "unknown"},
		{"FinishedAt", "2025-12-31T23:59:59Z", "unknown"},
		{"FinishedAt", "missing", "unknown"},
		{"Status", "created", "unverified"},
		{"Status", "running", ""},
	} {
		t.Run(tc.field+"-"+tc.want, func(t *testing.T) {
			state := exitedState()
			if tc.value == nil {
				delete(state, tc.field)
			} else {
				state[tc.field] = tc.value
			}
			c := sampleWithState(t, false, nil, state)
			if strings.Contains(c.actual, "private-runtime-diagnostic") {
				t.Fatal("retained a runtime error")
			}
			states := c.report(t)
			if states["Last exit"] != tc.want || states["Writable layer"] != "observed" {
				t.Fatal("exit and data observations confused", states)
			}
		})
	}
}

func TestDockerExitRequiresInactiveProcess(t *testing.T) {
	x := newLayers(t)
	driver := map[string]any{"Name": "overlay2", "Data": map[string]string{"UpperDir": x.paths.Upper, "LowerDir": x.paths.Lower}}
	for _, field := range []string{"Running", "Paused", "Dead", "Restarting", "Pid"} {
		for _, kind := range []string{"missing", "conflict"} {
			t.Run(field+"-"+kind, func(t *testing.T) {
				state := exitedState()
				if kind == "missing" {
					delete(state, field)
				} else if field == "Pid" {
					state[field] = 43761
				} else {
					state[field] = true
				}
				c := sampleWithState(t, true, driver, state)
				c.changes = "A /data"
				if strings.Contains(c.actual, "43761") {
					t.Fatal("private process ID")
				}
				x.check(t, c, "blocked")
				r, err := c.p.compare(t.Context(), "sample", x.store)
				checked(t, err)
				if r.State != "unknown" || c.report(t)["Runtime"] != "blocked" {
					t.Fatal("concealed conflicting process state")
				}
			})
		}
	}
	state := exitedState()
	state["ExitCode"] = 1
	c := sampleWithState(t, true, driver, state)
	c.changes = "A /data"
	x.check(t, c, "observed")
	r, err := c.p.compare(t.Context(), "sample", x.store)
	checked(t, err)
	if r.State != "stopped" {
		t.Fatal("exit state")
	}
	facts := map[string]string{}
	for _, v := range r.Checks {
		facts[v.Subject] = v.Status
	}
	if facts["Last exit"] != "blocked" || facts["Writable layer"] != "observed" {
		t.Fatal("application failure hidden by empty mount directories")
	}
}

func TestDockerExitEvidenceChanges(t *testing.T) {
	c := sample(t)
	run := c.p.Run
	c.p.Run = func(ctx context.Context, args ...string) (string, error) {
		value, err := run(ctx, args...)
		if args[len(args)-1] == "sample" && c.calls["target"] == 2 {
			value = strings.Replace(value, `"code":0`, `"code":1`, 1)
		}
		return value, err
	}
	if r, err := c.p.Compare(t.Context(), "sample"); err != ErrUnavailable || !reflect.DeepEqual(r, Report{}) {
		t.Fatal("stale exit data accepted")
	}
}
