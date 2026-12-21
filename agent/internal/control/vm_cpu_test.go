package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

func TestVMModelIsOptionalAndBoundToReviewedServers(t *testing.T) {
	a, b := twoPaired(t)
	a.s.Write.Forget()
	b.s.Write.Forget()
	var local, remote, localCPU, remoteCPU atomic.Int32
	a.s.vm.Run = vmFixture(t, true, &local)
	b.s.vm.Run = vmFixture(t, false, &remote)
	fit := func(counter *atomic.Int32, text string) func(context.Context, string, ...string) (string, error) {
		return func(ctx context.Context, input string, args ...string) (string, error) {
			counter.Add(1)
			if !strings.Contains(input, ">Sample-feature-model</model>") || strings.Contains(input, "sample-vm") ||
				strings.Join(args, " ") != "--readonly --connect qemu:///system cpu-compare /dev/stdin --validate" {
				t.Error("unexpected guest or query in host model check")
				return "", errors.New("bad input")
			}
			return text, nil
		}
	}
	a.s.vm.RunInput = fit(&localCPU, "Host CPU is a superset of CPU described in /dev/stdin")
	b.s.vm.RunInput = fit(&remoteCPU, "CPU described in /dev/stdin is incompatible with host CPU")
	desk, _ := adminDesk(t, a)
	q := desktopRequest{Action: "vm-compare", VM: &vmRequest{Name: "sample-vm", Destination: b.id.NodeID, CPUModel: "host-passthrough"}}
	if w := desk(q); w.Code == 200 || local.Load() != 0 || remote.Load() != 0 {
		t.Fatal("invalid candidate started a guest lookup")
	}
	q.VM.CPUModel = "Sample-feature-model"
	allowLink(t, b, a, federation.Permissions{})
	if w := desk(q); w.Code == 200 || remoteCPU.Load() != 0 || remote.Load() != 0 {
		t.Fatal("unauthorized peer ran a model probe")
	}
	allowLink(t, b, a, federation.Permissions{Inventory: true})
	for _, input := range []map[string]string{
		{"cpu_model": "<cpu/>"}, {"cpu_model": "--help"}, {"cpu_model": strings.Repeat("x", 97)}, {"name": "sample-vm", "cpu_model": q.VM.CPUModel},
	} {
		if code, _ := requestAccess(t, b, a, "vm-host", input); code == 200 || remote.Load() != 0 || remoteCPU.Load() != 0 {
			t.Fatal("unsafe request reached libvirt")
		}
	}
	before := localCPU.Load()
	w := desk(q)
	var result vmReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.CPUModel != q.VM.CPUModel ||
		localCPU.Load() != before+1 || remoteCPU.Load() != 1 || remote.Load() != 2 || len(result.Checks) < 4 {
		t.Fatal("signed optional CPU model request", w.Code, localCPU.Load(), remoteCPU.Load())
	}
	if result.Checks[0].Status != "observed" || result.Checks[1].Status != "blocked" || result.Checks[2].Status != "unverified" ||
		result.Checks[len(result.Checks)-1].Status != "blocked" {
		t.Fatal("host fit or transfer permission misreported", result.Checks)
	}
	b.s.vm.RunInput = fit(&remoteCPU, "unknown private-marker")
	if w = desk(q); w.Code != 200 || strings.Contains(w.Body.String(), "private-marker") || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		result.Checks[1].Status != "unknown" {
		t.Fatal("raw error or missing result reflected")
	}
	q.VM.CPUModel = ""
	before = remoteCPU.Load()
	if w = desk(q); w.Code != 200 || remoteCPU.Load() != before || strings.Contains(w.Body.String(), "cpu_model") {
		t.Fatal("unrequested CPU comparison")
	}
}
