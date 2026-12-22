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

const vmFixtureID = "00000000-0000-4000-8000-0000000000aa"
const vmFixtureCaps = `<capabilities><host><cpu><arch>x86_64</arch><model>SampleCPU</model></cpu><migration_features><live/></migration_features></host><guest><os_type>hvm</os_type><arch name="x86_64"><machine>pc-test-1</machine><domain type="kvm"/></arch></guest></capabilities>`

func vmFixture(t *testing.T, local bool, calls *atomic.Int32) func(context.Context, ...string) (string, error) {
	t.Helper()
	return func(ctx context.Context, args ...string) (string, error) {
		calls.Add(1)
		if _, ok := ctx.Deadline(); !ok || len(args) < 4 || strings.Join(args[:3], " ") != "--readonly --connect qemu:///system" {
			t.Error("missing VM read safeguards")
			return "", errors.New("invalid read")
		}
		cmd := strings.Join(args[3:], " ")
		switch cmd {
		case "capabilities":
			return vmFixtureCaps, nil
		case "version --daemon":
			return "Running against daemon: 10.4.0\nRunning hypervisor: QEMU 9.1.0", nil
		}
		if !local {
			t.Error("destination was asked to inspect a guest")
			return "", errors.New("unexpected command")
		}
		switch cmd {
		case "list --all --name":
			return "sample-vm", nil
		case "help migrate":
			return "private-marker", nil
		case "domjobinfo " + vmFixtureID + " --rawstats":
			return "Job type: 2\nprivate-marker", nil
		case "dominfo sample-vm", "dominfo " + vmFixtureID:
			return "Id: 8\nUUID: " + vmFixtureID + "\nName: sample-vm\nState: running\nPersistent: yes\nAutostart: disable\nManaged save: no", nil
		case "dumpxml " + vmFixtureID + " --inactive", "dumpxml " + vmFixtureID:
			return `<domain type="kvm"><name>sample-vm</name><uuid>` + vmFixtureID + `</uuid><memory unit="MiB">512</memory><vcpu>1</vcpu><cpu mode="custom"><model>SampleCPU</model></cpu><os><type arch="x86_64" machine="pc-test-1">hvm</type></os><devices><graphics passwd="private-marker"/></devices></domain>`, nil
		case "snapshot-list " + vmFixtureID + " --name", "checkpoint-list " + vmFixtureID + " --name":
			return "", nil
		}
		t.Error("unexpected command on source")
		return "", errors.New("private-marker")
	}
}

func TestVMComparisonIsLocalAdminOnlyWithSignedHostFacts(t *testing.T) {
	a, b := twoPaired(t)
	a.s.Write.Forget()
	b.s.Write.Forget()
	var here, there atomic.Int32
	a.s.vm.Run = vmFixture(t, true, &here)
	b.s.vm.Run = vmFixture(t, false, &there)
	desk, _ := adminDesk(t, a)
	if w := callDesk(t, a.s, encryptRequest(t, a.s, desktopRequest{Action: "vm-list"})); w.Code != 403 || here.Load() != 0 {
		t.Fatal("non-admin read VM inventory")
	}
	if code, _, _ := deliver(b, a.id.NodeID, "vm-host", []byte("{}"), ""); code != 403 || there.Load() != 0 {
		t.Fatal("unsigned host probe admitted")
	}
	if code, _ := requestAccess(t, b, a, "vm-host", map[string]string{"name": "sample-vm"}); code == 200 || there.Load() != 0 {
		t.Fatal("peer supplied a guest name")
	}
	if w := desk(desktopRequest{Action: "vm-list"}); w.Code != 200 || !strings.Contains(w.Body.String(), `"known":true`) || !strings.Contains(w.Body.String(), "sample-vm") || there.Load() != 0 {
		t.Fatal("local VM list changed a peer or failed")
	}
	req := desktopRequest{Action: "vm-compare", VM: &vmRequest{Name: "sample-vm", Destination: b.id.NodeID}}
	allowLink(t, b, a, federation.Permissions{})
	if w := desk(req); w.Code == 200 || there.Load() != 0 {
		t.Fatal("summary peer received host capabilities")
	}
	allowLink(t, b, a, federation.Permissions{Inventory: true})
	w := desk(req)
	var answer vmReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.Guest.Mode != "live" || !answer.Source.Live || !answer.Destination.Live || answer.Node != b.id.NodeID || len(answer.Checks) == 0 || there.Load() != 2 {
		t.Fatalf("local comparison did not check exactly the remote host, response %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "private-marker") || strings.Contains(w.Body.String(), vmFixtureID) {
		t.Fatal("raw definition details escaped")
	}
	if !strings.Contains(w.Body.String(), "Another VM job is running") || !strings.Contains(w.Body.String(), "Could not confirm the local live migration options") {
		t.Fatal("missing local migration conflicts")
	}
	if answer.Checks[len(answer.Checks)-1].Status != "blocked" {
		t.Fatal("comparison offered VM execution")
	}
	if signersOf(t, a)[b.id.NodeID] != b.id.Fingerprint || signersOf(t, b)[a.id.NodeID] != a.id.Fingerprint {
		t.Fatal("capabilities were not signed both ways")
	}
	before := here.Load()
	req.VM.Destination = a.id.NodeID
	if w := desk(req); w.Code == 200 || here.Load() != before {
		t.Fatal("accepted self move or accessed guest first")
	}
}

func TestVMNoLibvirtIsNotAnEmptyInventory(t *testing.T) {
	a := newPeer(t, 1)
	a.s.vm.Platform = func() (bool, bool) { return true, false }
	a.s.vm.Run = func(context.Context, ...string) (string, error) {
		t.Fatal("missing socket must not start libvirt")
		return "", nil
	}
	desk, _ := adminDesk(t, a)
	w := desk(desktopRequest{Action: "vm-list"})
	var answer vmList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.Known || !answer.Host.KVM || answer.Host.Probed || answer.Names != nil {
		t.Fatal("absence was reported as an empty VM host")
	}
	if n, note := a.s.evacuationVMs(context.Background()); n != 0 || !strings.Contains(note, "inventory unavailable") {
		t.Fatal("evacuation lost its warning")
	}
}
