package vmcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const testID = "00000000-0000-4000-8000-0000000000aa"
const capsXML = `<capabilities>
 <host><uuid>private-marker</uuid><cpu><arch>x86_64</arch><model>Sample-CPU</model></cpu><migration_features><live/></migration_features></host>
 <guest><os_type>hvm</os_type><arch name="x86_64"><machine>generic</machine><domain type="kvm"><machine canonical="pc-q35-9.1">q35</machine><machine>pc-q35-9.1</machine></domain>
 <domain type="qemu"><machine>unrelated</machine></domain></arch></guest>
</capabilities>`
const sampleXML = `<domain type="kvm">
 <name>guest-a</name><uuid>` + testID + `</uuid><memory unit="KiB">2097152</memory><vcpu>2</vcpu>
 <os><type arch="x86_64" machine="pc-q35-9.1">hvm</type></os>
 <cpu mode="custom"><model>Sample-CPU</model></cpu>
 <devices>
 <disk type="file" device="disk"><driver type="qcow2" name="qemu"/><source file="/fixture/private-marker.qcow2"/><target bus="virtio" dev="vda"/></disk>
 <interface type="bridge"><mac address="02:00:00:00:00:01"/><source bridge="br0"/><model type="virtio"/></interface>
 <graphics type="vnc" passwd="private-marker"/>
 </devices></domain>`
const details = "Id: 7\nName: guest-a\nUUID: " + testID + "\nState: running\nPersistent: yes\nAutostart: disable\nManaged save: no\nDescription: private-marker"

func simulated(t *testing.T) (Probe, map[string]string) {
	t.Helper()
	data := map[string]string{
		"list --all --name":                     "guest-a\n",
		"capabilities":                          capsXML,
		"version --daemon":                      "Using library: libvirt 9.0.0\nRunning against daemon: 10.4.0\nRunning hypervisor: QEMU 9.1.2",
		"dominfo guest-a":                       details,
		"dominfo " + testID:                     details,
		"dumpxml " + testID + " --inactive":     sampleXML,
		"dumpxml " + testID:                     sampleXML,
		"snapshot-list " + testID + " --name":   "",
		"checkpoint-list " + testID + " --name": "",
		"domblkinfo " + testID + " vda":         "Capacity: 10737418240\nAllocation: 42",
		"help migrate":                          migrationHelp(),
		"domjobinfo " + testID + " --rawstats":  "Job type: 0\n\n",
		"domblkerror " + testID:                 "No errors found\n",
		"blockjob " + testID + " vda --info":    "No current block job for vda\n",
	}
	p := Probe{Platform: func() (bool, bool) { return true, true }, Run: func(ctx context.Context, args ...string) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("no deadline")
		}
		if len(args) < 4 || !slices.Equal(args[:3], []string{"--readonly", "--connect", "qemu:///system"}) {
			t.Fatal("unexpected transport")
		}
		cmd := strings.Join(args[3:], " ")
		if raw, ok := data[cmd]; ok {
			return raw, nil
		}
		t.Fatalf("unexpected command %s", cmd)
		return "", errors.New("private-marker")
	}}
	return p, data
}
func TestReadOnlyVMViews(t *testing.T) {
	p, data := simulated(t)
	ctx := context.Background()
	h := p.Host(ctx)
	if !h.Valid() || !h.KVM || !h.Socket || !h.Probed || !h.Live || h.QEMU != "9.1.2" || h.Libvirt != "10.4.0" || !slices.Equal(h.Machines, []string{"pc-q35-9.1"}) {
		t.Fatalf("capabilities: %+v", h)
	}
	g, err := p.Guest(ctx, "guest-a")
	if err != nil || g.State != "running" || g.Mode != "live" || g.MemoryMiB != 2048 || g.VCPUs != 2 || g.Firmware != "BIOS" || len(g.Disks) != 1 || g.Disks[0].Capacity != 10<<30 || len(g.NICs) != 1 || g.NICs[0].Bridge != "br0" || len(g.Issues) != 0 {
		t.Fatalf("guest %+v %v", g, err)
	}
	results := Compare(g, h, h)
	if results[len(results)-1].Status != "blocked" {
		t.Fatal("the diagnostic permitted a transfer")
	}
	raw, _ := json.Marshal([]any{g, h, results})
	for _, s := range []string{"private-marker", testID, "02:00:00", "/fixture/", "<domain", "passwd"} {
		if strings.Contains(string(raw), s) {
			t.Fatal("unprojected VM data escaped")
		}
	}
	stopped := strings.NewReplacer("running", "shut off", "Id: 7", "Id: -").Replace(details)
	data["dominfo guest-a"], data["dominfo "+testID] = stopped, stopped
	delete(data, "dumpxml "+testID)
	g, err = p.Guest(ctx, "guest-a")
	if err != nil || g.Mode != "offline" || g.State != "stopped" {
		t.Fatal("a stopped VM should not require an active definition")
	}
}

func TestCompareRecognizesRestrictedOfflineLayout(t *testing.T) {
	p, data := simulated(t)
	ctx := context.Background()
	for _, ref := range []string{"guest-a", testID} {
		data["dominfo "+ref] = strings.Replace(details, "running", "shut off", 1)
	}
	g, err := p.Guest(ctx, "guest-a")
	if err != nil || g.offlineLayout != "unsupported" {
		t.Fatal("unsupported definition passed the offline profile")
	}
	for profile, want := range map[string]string{"host": "blocked", "unsupported": "blocked", "named": "observed", "": ""} {
		g.offlineLayout = profile
		seen := ""
		for _, item := range Compare(g, Host{}, Host{}) {
			if item.Subject == "Offline layout" {
				seen = item.Status
			}
			if strings.Contains(item.Detail, "private-marker") || strings.Contains(item.Detail, testID) {
				t.Fatal("private domain details in report")
			}
		}
		if seen != want {
			t.Fatalf("%q gave %q, expected %q", profile, seen, want)
		}
	}
}

func TestVMEmptyChainTerminatorAndDisconnectedGuest(t *testing.T) {
	p, data := simulated(t)
	start, end := strings.Index(sampleXML, "<interface"), strings.Index(sampleXML, "</interface>")+len("</interface>")
	isolated := sampleXML[:start] + sampleXML[end:]
	saved, live := "dumpxml "+testID+" --inactive", "dumpxml "+testID
	data[saved] = isolated
	add := func(xml string) string { return strings.Replace(isolated, "</disk>", xml+"</disk>", 1) }
	read := func() Guest {
		t.Helper()
		g, err := p.Guest(context.Background(), "guest-a")
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	for _, empty := range []string{"<backingStore/>", "<backingStore> \n </backingStore>"} {
		data[live] = add(empty)
		g := read()
		if len(g.Issues) != 0 || g.NICs == nil || len(g.NICs) != 0 || g.Mode != "live" {
			t.Fatal("empty terminator changed the definition", g.Issues)
		}
		var offline, blocked bool
		for _, o := range Compare(g, Host{}, Host{}) {
			if o.Subject == "Network" && o.Status == "observed" && strings.Contains(o.Detail, "isolation") {
				offline = true
			}
			if o.Subject == "Ownership" && o.Status == "blocked" {
				blocked = true
			}
		}
		if !offline || !blocked {
			t.Fatal("disconnected guest requires preserved isolation and ownership review")
		}
	}
	for _, other := range []string{`<backingStore type="file"/>`, `<backingStore index="1"/>`,
		"<backingStore><source/></backingStore>", "<backingStore><format/></backingStore>", "<backingStore>unknown</backingStore>"} {
		data[saved], data[live] = isolated, add(other)
		if !strings.Contains(strings.Join(read().Issues, " "), "running definition differs") {
			t.Fatal("active attachment ignored", other)
		}
		data[saved] = data[live]
		if !strings.Contains(strings.Join(read().Issues, " "), "backing chain") {
			t.Fatal("backing dependency ignored", other)
		}
	}
	data[saved], data[live] = isolated, sampleXML
	if !strings.Contains(strings.Join(read().Issues, " "), "running definition differs") {
		t.Fatal("hotplugged adapter ignored")
	}
}

func TestGuestStateAndDependencyRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, old, new, issue string }{
		{"TPM", "</devices>", "<tpm/></devices>", "TPM"},
		{"passthrough", "</devices>", "<hostdev/></devices>", "host device"},
		{"NVRAM", "</os>", "<nvram>/fixture/private-marker</nvram></os>", "NVRAM"},
		{"encrypted", "</disk>", "<encryption/></disk>", "protected disk"},
		{"backing", "</disk>", `<backingStore type="file"/></disk>`, "backing chain"},
		{"block", `type="file"`, `type="block"`, "unsupported storage"},
		{"CPU", `mode="custom"`, `mode="host-passthrough"`, "CPU configuration"},
		{"pin", "</cpu>", "</cpu><cputune/>", "pinning"},
		{"VLAN", "</interface>", "<vlan/></interface>", "VLAN"},
		{"invalid bridge", `bridge="br0"`, `bridge="/private-marker"`, "named bridge"},
		{"network MAC", "02:00:00:00:00:01", "ff:ff:ff:ff:ff:ff", "network address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, data := simulated(t)
			data["dumpxml "+testID+" --inactive"] = strings.Replace(sampleXML, tc.old, tc.new, 1)
			g, err := p.Guest(ctx, "guest-a")
			if err != nil || !strings.Contains(strings.Join(g.Issues, " "), tc.issue) || !strings.Contains(strings.Join(g.Issues, " "), "differs") {
				t.Fatalf("missed dependency: %v %v", g.Issues, err)
			}
			raw, _ := json.Marshal(g)
			if strings.Contains(string(raw), "private-marker") {
				t.Fatal("a dependency disclosed local metadata")
			}
		})
	}
	p, data := simulated(t)
	data["snapshot-list "+testID+" --name"] = "private-marker"
	data["domblkinfo "+testID+" vda"] = "Capacity: nonsense"
	info := strings.NewReplacer("running", "paused", "disable", "enable", "Managed save: no", "Managed save: yes").Replace(details)
	data["dominfo guest-a"], data["dominfo "+testID] = info, info
	g, err := p.Guest(ctx, "guest-a")
	if err != nil || g.Mode != "blocked" {
		t.Fatal("unknown state not blocked")
	}
	msg := strings.Join(g.Issues, " ")
	for _, want := range []string{"Managed-save", "Autostart", "Snapshots", "capacity"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing warning %s", want)
		}
	}
}

func TestInventoryFailureIsNeverEmptySuccess(t *testing.T) {
	ctx := context.Background()
	p, data := simulated(t)
	for _, v := range []string{"dup\ndup", "unknown/path", "-option", "guest\tstate", " leading", "guest\x00end", strings.Repeat("a", maxOutput+1)} {
		data["list --all --name"] = v
		if _, err := p.Names(ctx); !errors.Is(err, ErrInventory) {
			t.Fatal("invalid inventory accepted")
		}
	}
	data["list --all --name"] = ""
	if names, err := p.Names(ctx); err != nil || names == nil || len(names) != 0 {
		t.Fatal("successful empty list lost")
	}
	p.Platform = func() (bool, bool) { return true, false }
	p.Run = func(context.Context, ...string) (string, error) {
		t.Fatal("tried to launch libvirt without a socket")
		return "", nil
	}
	if h := p.Host(ctx); !h.KVM || h.Probed || h.Socket || !h.Valid() {
		t.Fatal("KVM device mistaken for libvirt")
	}
	if _, err := p.Names(ctx); !errors.Is(err, ErrInventory) {
		t.Fatal("missing socket accepted")
	}
	for _, n := range []string{"-option", "host/path", "guest;start", "foo\n"} {
		if _, err := p.Guest(ctx, n); !errors.Is(err, ErrGuest) {
			t.Fatal("bad input accepted")
		}
	}
	var out limitedOutput
	if _, err := out.Write(make([]byte, maxOutput)); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte("x")); err == nil || out.b.Len() != maxOutput {
		t.Fatal("unbounded native output")
	}
}
func TestVMInputsAreBoundedAndIdentityIsRechecked(t *testing.T) {
	for _, replacement := range [][2]string{
		{"<name>", "<name>other</name><name>"},
		{"<uuid>", "<uuid>another</uuid><uuid>"},
		{"<target ", "<target dev='vdb'/><target "},
		{"<source bridge", "<source bridge='other'/><source bridge"},
	} {
		raw := strings.Replace(sampleXML, replacement[0], replacement[1], 1)
		if _, ok := inspectDomain(raw, testID, "guest-a"); ok {
			t.Fatal("ambiguous XML child accepted")
		}
	}
	for _, raw := range []string{sampleXML + sampleXML, "<!DOCTYPE domain>" + sampleXML, strings.Repeat("<x>", 40) + strings.Repeat("</x>", 40), strings.Replace(sampleXML, `type="kvm"`, `type="kvm" type="qemu"`, 1), strings.Replace(sampleXML, "</domain>", `<q:commandline xmlns:q="urn:test"/></domain>`, 1), strings.Replace(sampleXML, testID, "other", 1)} {
		p, data := simulated(t)
		data["dumpxml "+testID+" --inactive"] = raw
		if _, err := p.Guest(context.Background(), "guest-a"); !errors.Is(err, ErrGuest) {
			t.Fatal("ambiguous or unrecognized XML accepted")
		}
	}
	p, data := simulated(t)
	data["dominfo "+testID] = strings.Replace(details, "Id: 7", "Id: 8", 1)
	if _, err := p.Guest(context.Background(), "guest-a"); !errors.Is(err, ErrGuest) {
		t.Fatal("guest restarted during review")
	}
	p.Run = func(context.Context, ...string) (string, error) {
		return "private-marker", fmt.Errorf("private-marker")
	}
	if _, err := p.Guest(context.Background(), "guest-a"); err != ErrGuest {
		t.Fatal("native error escaped")
	}
}
func TestIncompatibleHostsDoNotPermitOfflineFallback(t *testing.T) {
	p, _ := simulated(t)
	h := p.Host(context.Background())
	g, err := p.Guest(context.Background(), "guest-a")
	if err != nil {
		t.Fatal(err)
	}
	b := h
	b.Machines = []string{"pc-q35-8.1"}
	b.Live = false
	b.CPU = "Different"
	observations := Compare(g, h, b)
	states := map[string]string{}
	for _, o := range observations {
		states[o.Subject] = o.Status
	}
	if states["Destination"] != "blocked" || states["Live transfer"] != "blocked" || states["CPU"] != "unverified" || states["Encrypted transport"] != "unverified" || states["Ownership"] != "blocked" || states["Stopped guest"] != "" {
		t.Fatal(states)
	}
	for _, bad := range []Host{{Probed: true}, {Socket: true, Probed: true, Architecture: "x86_64", Machines: []string{"z", "a"}}, {Probed: false, CPU: "private-marker"}, {Socket: true, Probed: true, Architecture: "x86_64", Libvirt: "/private-marker"}} {
		if bad.Valid() {
			t.Fatal("invalid peer capability reply accepted")
		}
	}
}
