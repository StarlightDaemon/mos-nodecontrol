package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestVMCapacityAvailableMemory(t *testing.T) {
	const total = "MemTotal:       4096 kB\n"
	for _, raw := range []string{
		"", total, "MemAvailable: 1 kB\n", total + "MemAvailable: 4097 kB",
		total + "MemAvailable: 128", total + "MemAvailable: +123 kB", total + "MemAvailable: 23 kb",
		total + "MemAvailable: 1.2 kB", total + "MemAvailable: 1024 kB private",
		"MemTotal: 18446744073709551615 kB\nMemAvailable: 23 kB",
		total + total + "MemAvailable: 1 kB", total + "MemAvailable: 1 kB\nMemAvailable: 2 kB",
	} {
		if availableVMMemory([]byte(raw)) != nil {
			t.Fatal("invalid or ambiguous memory estimate")
		}
	}
	for raw, want := range map[string]uint64{
		total + "MemAvailable: 0 kB":                      0,
		total + "MemAvailable: 2047 kB":                   1,
		"MemAvailable:\t4096 kB\nMemFree: 1 kB\n" + total: 4,
	} {
		if n := availableVMMemory([]byte(raw)); n == nil || *n != want {
			t.Fatal("wrong memory estimate")
		}
	}
}

func TestVMCapacityReplyIsBounded(t *testing.T) {
	var dst vmHostReply
	for _, raw := range []string{
		`null`, `{}{}`, `{"available":1}`,
		`{"available":{"memory_mib":-1}}`,
		`{"available":{"memory_mib":17592186044416}}`,
		`{"available":{"pool_mib":17592186044416}}`,
		`{"available":{"pool_mib":0,"Pool_MiB":1}}`,
		`{"available":{"pool_mib":1},"available":{}}`,
		`{"available":{"pool_mib":2,"path":"private-marker"}}`,
		`{"probed":true,"socket":false}`,
	} {
		if decodeVMHost([]byte(raw), &dst) == nil {
			t.Fatal("accepted malformed capability reply")
		}
	}
	if decodeVMHost([]byte(`{"available":{"memory_mib":0,"pool_mib":1}}`), &dst) != nil || dst.Available.MemoryMiB == nil || *dst.Available.MemoryMiB != 0 || dst.Available.PoolMiB == nil || *dst.Available.PoolMiB != 1 {
		t.Fatal("lost capacity values")
	}
	if decodeVMHost([]byte(`{"socket":true,"kvm":true}`), &dst) != nil || dst.Available.MemoryMiB != nil || dst.Available.PoolMiB != nil {
		t.Fatal("stale snapshot on old answer")
	}
}

func TestVMCapacityIsMeasuredOnlyForInventory(t *testing.T) {
	a, b := twoPaired(t)
	var here, there, measured atomic.Int32
	probe := vmFixture(t, true, &here)
	a.s.vm.Run = func(ctx context.Context, args ...string) (string, error) {
		switch args[3] {
		case "domblkinfo":
			return "Capacity: 1073741825\nPhysical: 1024\nAllocation: 512", nil
		case "blockjob":
			if strings.Join(args[4:], " ") != vmFixtureID+" vda --info" {
				t.Error("unexpected disk query")
			}
			return "No current block job for vda", nil
		case "domblkerror":
			return "", nil
		}
		raw, err := probe(ctx, args...)
		if args[3] == "dumpxml" {
			raw = strings.Replace(raw, "<devices>", `<devices><disk type="file" device="disk"><driver name="qemu" type="raw"/><source file="/private-marker/sample"/><target dev="vda" bus="virtio"/></disk>`, 1)
		}
		return raw, err
	}
	b.s.vm.Run = vmFixture(t, false, &there)
	h := b.s.plan
	h.proc = testutil.TempDir(t)
	testutil.WriteFile(t, filepath.Join(h.proc, "meminfo"), "MemTotal: 2097152 kB\nMemAvailable: 524287 kB\n")
	h.vmSpace = func(mounts, path string) (uint64, error) {
		measured.Add(1)
		if mounts != b.s.Config.MountInfoPath || path != b.s.Config.PoolMountPath() {
			t.Error("unchecked pool")
		}
		return 1024, nil
	}
	desk, audit := adminDesk(t, a)
	q := desktopRequest{Action: "vm-compare", VM: &vmRequest{Name: "sample-vm", Destination: b.id.NodeID}}
	allowLink(t, b, a, federation.Permissions{})
	if w := desk(q); w.Code == 200 || measured.Load() != 0 || there.Load() != 0 {
		t.Fatal("used summary permission")
	}
	allowLink(t, b, a, federation.Permissions{Inventory: true})
	for _, raw := range []string{`{"available":{}}`, `{"cpu_model":"SampleCPU","cpu_model":"OtherCPU"}`, `{"pool":"pool"}`, `{"name":"sample-vm"}`} {
		route := "vm-host"
		if code, _ := deliverMethod(b, "POST", a.id.NodeID, route, []byte(raw), signAs(t, a, b, "POST", route, []byte(raw))); code == 200 || measured.Load() != 0 {
			t.Fatal("peer selected resource")
		}
	}
	w := desk(q)
	var result vmReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || measured.Load() != 1 || len(result.Checks) < 3 || result.Checks[0].Status != "blocked" || result.Checks[1].Status != "blocked" || !strings.Contains(result.Checks[0].Detail, "511 MiB") || !strings.Contains(result.Checks[1].Detail, "1025 MiB") || result.Checks[len(result.Checks)-1].Subject != "Ownership" {
		t.Fatalf("missing independent shortages, HTTP %d, calls %d", w.Code, measured.Load())
	}
	code, raw := requestAccess(t, b, a, "vm-host", struct{}{})
	if code != 200 || !strings.Contains(raw, `"memory_mib":511`) || !strings.Contains(raw, `"pool_mib":1024`) {
		t.Fatal("missing signed facts")
	}
	for _, private := range []string{"sample-vm", "private-marker", vmFixtureID, b.s.Config.PoolMountPath(), h.proc, "MemAvailable", "1073741825"} {
		if strings.Contains(raw, private) || strings.Contains(strings.Join(*audit, " "), private) {
			t.Fatal("guest or machine details escaped into capacity reply or audit")
		}
	}
	if strings.Contains(w.Body.String(), "private-marker") {
		t.Fatal("returned a private path")
	}
}

func TestVMCapacityMissingAndCancelled(t *testing.T) {
	h := &planHooks{}
	s := &Service{Config: config.Defaults(), plan: h}
	s.Config.PoolsRoot, s.Config.LogPool = testutil.TempDir(t), "sample"
	h.proc = testutil.TempDir(t)
	data := filepath.Join(h.proc, "meminfo")
	testutil.WriteFile(t, data, "MemTotal: 2048 kB\nMemAvailable: 1024 kB\n")
	h.vmSpace = func(string, string) (uint64, error) { return 4096, errors.New("private marker") }
	if v := s.vmAvailable(t.Context()); v.MemoryMiB == nil || *v.MemoryMiB != 1 || v.PoolMiB != nil {
		t.Fatal("credited failed measurement")
	}
	must(t, os.Rename(data, data+".test"))
	must(t, os.Symlink(data+".test", data))
	h.vmSpace = func(string, string) (uint64, error) { return 0, nil }
	if v := s.vmAvailable(t.Context()); v.MemoryMiB != nil || v.PoolMiB == nil || *v.PoolMiB != 0 {
		t.Fatal("followed a symlink or lost a full pool")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.vmSpace = func(string, string) (uint64, error) { cancel(); return 10, nil }
	if v := s.vmAvailable(ctx); v.PoolMiB != nil || v.MemoryMiB != nil {
		t.Fatal("accepted cancelled estimate")
	}
	h.vmSpace = func(string, string) (uint64, error) { t.Fatal("unnecessary capacity read"); return 0, nil }
	s.vmAvailable(ctx)
	s.Config.LogPool = ""
	if v := s.vmAvailable(t.Context()); v.PoolMiB != nil {
		t.Fatal("measured an absent pool")
	}
}

func TestVMCapacityLoginExpires(t *testing.T) {
	a, b := twoPaired(t)
	var here, there atomic.Int32
	a.s.vm.Run = vmFixture(t, true, &here)
	b.s.vm.Run = vmFixture(t, false, &there)
	desk, _ := adminDesk(t, a)
	q := desktopRequest{Action: "vm-compare", VM: &vmRequest{Name: "sample-vm", Destination: b.id.NodeID}}
	expireDuringRead(t, a, desk, desktopRequest{Action: "vm-list"})
	a.s.plan.native = func(context.Context, ...string) (string, error) { return "", errors.New("unknown identity") }
	expireDuringRead(t, a, desk, desktopRequest{Action: "vm-storage", VMStorage: &vmStorageQuery{}})
	expireDuringRead(t, a, desk, q)
	if there.Load() != 0 {
		t.Fatal("expired login still contacted destination")
	}
	saved := a.s.Federation.Inventory
	defer func() { a.s.Federation.Inventory = saved }()
	var checked atomic.Int32
	a.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		checked.Add(1)
		code := http.StatusOK
		if there.Load() > 0 {
			code = http.StatusForbidden
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	w := desk(q)
	if checked.Load() != 3 || there.Load() != 2 || w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(w.Body.String()) != "refresh the MOS administrator session" {
		t.Fatal("revoked during destination read")
	}
}

func TestVMCapacityRevokedInventory(t *testing.T) {
	a, b := twoPaired(t)
	var there atomic.Int32
	b.s.vm.Run = vmFixture(t, false, &there)
	// Revoke the grant after native reads, before the destination replies.
	b.s.plan.vmSpace = func(string, string) (uint64, error) {
		allowLink(t, b, a, federation.Permissions{})
		return 73185, nil
	}
	code, raw := requestAccess(t, b, a, "vm-host", struct{}{})
	if code == 200 || there.Load() != 2 || strings.Contains(raw, "73185") || strings.Contains(raw, "SampleCPU") {
		t.Fatal("late inventory revocation ignored")
	}
}
