package vmcheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCPUModelUsesReadOnlyInput(t *testing.T) {
	const supported = "Host CPU is a superset of CPU described in /dev/stdin"
	for _, tc := range []struct {
		text string
		err  error
		want ModelFit
	}{
		{supported + "\n\n", nil, Superset},
		{"Host CPU is identical to CPU described in /dev/stdin\n", nil, Identical},
		{"CPU described in /dev/stdin is incompatible with host CPU", nil, Incompatible},
		{"", nil, Unknown},
		{supported, errors.New("unavailable"), Unknown},
		{supported + "\nother text", nil, Unknown},
		{supported + "\x00", nil, Unknown},
		{strings.Repeat("x", maxOutput+1), nil, Unknown},
	} {
		calls := 0
		p := Probe{RunInput: func(ctx context.Context, input string, args ...string) (string, error) {
			calls++
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 3*time.Second ||
				input != `<cpu match="exact"><model fallback="forbid">Test-x86-v2</model></cpu>`+"\n" ||
				strings.Join(args, " ") != "--readonly --connect qemu:///system cpu-compare /dev/stdin --validate" {
				t.Error("unexpected query")
			}
			return tc.text, tc.err
		}}
		if got := p.CheckModel(context.Background(), "Test-x86-v2"); got != tc.want || !got.Valid() || calls != 1 {
			t.Fatalf("comparison returned %q, expected %q", got, tc.want)
		}
	}
	p := Probe{RunInput: func(context.Context, string, ...string) (string, error) {
		t.Fatal("queried libvirt for unsafe model or cancelled request")
		return "", nil
	}}
	for _, v := range []string{"", " ", "--version", "@host", "/path", "name<other/>", "name\n", "'", "host-model", "HOST-PASSTHROUGH", "Max", "host", "unknown", "Native", "default", "x\x00", strings.Repeat("x", 97)} {
		if p.CheckModel(context.Background(), v) != Unknown || CPUModel(v) {
			t.Error("unsafe model accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if p.CheckModel(ctx, "generic") != Unknown || ModelFit("").Valid() || ModelFit("private-detail").Valid() {
		t.Fatal("unrecognized comparison")
	}
}

func TestHostCPUFlagsStayLocal(t *testing.T) {
	p, data := simulated(t)
	const tag = `<feature name="test-private"/>`
	for _, tc := range []struct {
		xml   string
		count int
	}{
		{tag, 1}, {tag + tag, 0}, {tag + `<feature name="another"/>`, 2}, {tag + `<feature/>`, 0},
		{`<feature name="project/guest"/>`, 0},
	} {
		data["capabilities"] = strings.Replace(capsXML, "</cpu>", tc.xml+"</cpu>", 1)
		h := p.Host(context.Background())
		if !h.Probed || !h.Valid() || h.FeatureCount != tc.count {
			t.Fatal("feature count", h.FeatureCount, tc.count)
		}
		wire, _ := json.Marshal(h)
		if strings.Contains(string(wire), "test-private") {
			t.Fatal("raw CPU features in inventory")
		}
	}
	for _, h := range []Host{{FeatureCount: -1}, {FeatureCount: 1}, {Socket: true, Probed: true, Architecture: "x86_64", CPU: "Test", FeatureCount: maxCPUFeatures + 1}} {
		if h.Valid() {
			t.Fatal("unbounded or ungrounded count")
		}
	}
	a := p.Host(context.Background())
	b := a
	for _, counts := range [][2]int{{3, 4}, {3, 3}, {3, 0}} {
		a.FeatureCount, b.FeatureCount = counts[0], counts[1]
		found := false
		for _, o := range Compare(Guest{}, a, b) {
			if o.Subject == "CPU" {
				found = true
				if o.Status != "unverified" || strings.Contains(o.Detail, "different numbers") != (counts[1] == 4) {
					t.Fatal(o)
				}
			}
		}
		if !found {
			t.Fatal("missing CPU warning")
		}
	}
	if checks := ModelChecks(Incompatible, Unknown); len(checks) != 3 || checks[0].Status != "blocked" || checks[1].Status != "unknown" || checks[2].Status != "unverified" {
		t.Fatal(checks)
	}
}
