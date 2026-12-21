package vmguard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const sampleID = "00000000-0000-4000-8000-0000000000bb"

const topo = `<topology sockets="1" dies="1" clusters="1" cores="1" threads="1"/>`
const custom = `<cpu mode="custom" match="exact" check="full"><model fallback="forbid">Sample-v1</model>` + topo + `<feature policy="require" name="ssse3"/></cpu>`
const host = `<cpu mode="host-passthrough" check="none" migratable="on">` + topo + `<cache mode="passthrough"/></cpu>`
const nic = `<interface type="bridge"><mac address="02:00:00:00:00:01"/><source bridge="br0"/><model type="virtio"/>
 <address type="pci" domain="0x0000" bus="0x00" slot="0x06" function="0x0"/></interface>`
const layout = `<domain type="kvm">
 <name>orbit</name><uuid>` + sampleID + `</uuid><memory unit="KiB">131072</memory><currentMemory unit="KiB">131072</currentMemory>
 <vcpu placement="static">1</vcpu>
 <os><type arch="x86_64" machine="pc-i440fx-9.0">hvm</type><boot dev="hd"/></os>
 <features><acpi/><apic/></features>
 ` + custom + `
 <clock offset="utc"><timer name="rtc" tickpolicy="catchup"/><timer name="pit" tickpolicy="delay"/><timer name="hpet" present="no"/></clock>
 <on_poweroff>destroy</on_poweroff><on_reboot>restart</on_reboot><on_crash>destroy</on_crash>
 <devices>
  <emulator>/usr/bin/qemu-system-x86_64</emulator>
  <disk type="file" device="disk">
   <driver name="qemu" type="raw" cache="writeback" discard="unmap"/>
   <source file="/mnt/tank/guests/orbit/root.raw"/>
   <target bus="virtio" dev="vda"/>
   <address type="pci" domain="0x0000" bus="0x00" slot="0x04" function="0x0"/>
  </disk>
  <controller type="usb" index="0" model="qemu-xhci" ports="15">
   <address type="pci" domain="0x0000" bus="0x00" slot="0x02" function="0x0"/>
  </controller>
  <controller type="pci" index="0" model="pci-root"/>
  <serial type="pty"><target type="isa-serial" port="0"><model name="isa-serial"/></target></serial>
  <console type="pty"><target type="serial" port="0"/></console>
  <input type="tablet" bus="usb"><address type="usb" bus="0" port="1"/></input>
  <input type="keyboard" bus="ps2"/><input type="mouse" bus="ps2"/>
  <audio id="1" type="none"/>
  <memballoon model="virtio"><address type="pci" domain="0x0000" bus="0x00" slot="0x05" function="0x0"/></memballoon>
 </devices></domain>`

func parsed(t *testing.T, s string) Definition {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func approved() Approval {
	return Approval{Name: "orbit", UUID: sampleID, Pool: "/mnt/tank", RelativeDisk: "guests/orbit/root.raw", Bytes: 1 << 20, RuntimeUID: 61001}
}

func TestDefinitionAndApproval(t *testing.T) {
	d := parsed(t, layout)
	a := approved()
	if !d.approved(a) || d.HostCPU() {
		t.Fatal("named profile not recognized")
	}
	formatted := strings.ReplaceAll(strings.Replace(layout, `bus="virtio" dev="vda"`, `dev="vda" bus="virtio"`, 1), "\n", "")
	if d != parsed(t, formatted) {
		t.Fatal("incidental formatting changes the binding")
	}
	other := parsed(t, strings.Replace(layout, custom, host, 1))
	if !other.HostCPU() || other.digest == d.digest {
		t.Fatal("CPU substitution")
	}
	connected := parsed(t, strings.Replace(layout, "</devices>", nic+"</devices>", 1))
	if connected.approved(a) || connected.digest == d.digest {
		t.Fatal("unexpected network")
	}
	a.Bridge = "br0"
	if !connected.approved(a) || d.approved(a) {
		t.Fatal("wrong bridge")
	}
	for _, x := range []any{d, a, Registration{binding: d.digest}} {
		b, err := json.Marshal(x)
		s := fmt.Sprintf("%v %+v %#v", x, x, x)
		if err != nil || string(b) != "{}" || strings.Contains(s, "orbit") || strings.Contains(s, "tank") || strings.Contains(s, "61001") || strings.Contains(s, sampleID) || strings.Contains(s, "[32]") {
			t.Fatal("local evidence escaped")
		}
	}
}

func TestClosedDomainSchema(t *testing.T) {
	for _, change := range [][2]string{
		{"<domain", "<?xml version='1.0'?><domain"},
		{"<domain", "<!DOCTYPE domain><domain"},
		{"<domain", "<!-- comment --><domain"},
		{"<domain", `<domain xmlns:q="urn:extras"`},
		{"<domain", `<domain type="kvm"`},
		{"<name>", "<name>../"},
		{"<name>", "<name>orbit</name><name>"},
		{sampleID, strings.ToUpper(sampleID)},
		{"</uuid>", "</uuid><metadata/>"},
		{"<os>", "<os><loader>/private-marker</loader>"},
		{"<os>", "<os><nvram>/private-marker</nvram>"},
		{"<os>", "<os><kernel>/private-marker</kernel>"},
		{"<apic/>", "<apic>hidden</apic>"},
		{"131072", "131073"},
		{"pc-i440fx-9.0", "pc"},
		{"qemu-system-x86_64", "private-marker"},
		{`threads="1"`, `threads="2"`},
		{"forbid", "allow"},
		{"require", "optional"},
		{`<timer name="rtc"`, `<timer name="rtc" tickpolicy="catchup"/><timer name="rtc"`},
		{"/guests/", "/../guests/"},
		{"/guests/", "//guests/"},
		{"/guests/", "/.hidden/"},
		{`type="raw"`, `type="qcow2"`},
		{"</disk>", "<backingStore/></disk>"},
		{"</disk>", "<auth username='private-marker'/></disk>"},
		{"</disk>", "<shareable/></disk>"},
		{"</disk>", "</disk><disk/>"},
		{"0x05", "0x04"},
		{`port="1"`, `port="16"`},
		{"pci-root", "pcie-root"},
		{"<devices>", "<devices>intruder"},
		{"<devices>", "<devices><hostdev/>"},
		{"<devices>", "<devices><graphics passwd='private-marker'/>"},
		{"<devices>", "<devices><q:commandline/>"},
		{"<devices>", "<devices><filesystem/>"},
		{"<devices>", "<devices>" + nic + nic},
		{"<devices>", "<devices>" + strings.Replace(nic, "02:", "03:", 1)},
		{"<devices>", "<devices>" + strings.Replace(nic, "br0", "lo", 1)},
		{"</domain>", "</domain><domain/>"},
		{"</domain>", "</domain>" + strings.Repeat(" ", 128<<10)},
		{"<devices>", "<devices>" + strings.Repeat("<x/>", 260)},
		{"<devices>", "<devices>" + strings.Repeat("<x>", 9) + strings.Repeat("</x>", 9)},
		{"</domain>", ""},
	} {
		raw := strings.Replace(layout, change[0], change[1], 1)
		if d, err := Parse(raw); raw == layout || err != ErrDefinition || d != (Definition{}) {
			t.Fatalf("failed closed-schema case for %q", change[0])
		}
	}
}

func TestIndependentApproval(t *testing.T) {
	d := parsed(t, layout)
	for i, change := range []func(*Approval){
		func(a *Approval) { a.Name = "other" },
		func(a *Approval) { a.UUID = sampleID[:35] + "1" },
		func(a *Approval) { a.Bridge = "br0" },
		func(a *Approval) { a.Pool = "/mnt/other" },
		func(a *Approval) { a.Pool += "/." },
		func(a *Approval) { a.RelativeDisk = "guests/../" + a.RelativeDisk },
		func(a *Approval) { a.RelativeDisk = "/" + a.RelativeDisk },
		func(a *Approval) { a.RelativeDisk = "guests/orbit/other.raw" },
		func(a *Approval) { a.Bytes = 0 },
		func(a *Approval) { a.Bytes++ },
		func(a *Approval) { a.Bytes = 1 << 53 },
		func(a *Approval) { a.RuntimeUID = 0 },
		func(a *Approval) { a.RuntimeUID = 65534 },
	} {
		a := approved()
		change(&a)
		if d.approved(a) {
			t.Fatalf("unexpected approval for case %d", i)
		}
	}
	for _, path := range []string{"orbit/root.raw", "docker/orbit/root.raw", "lxc/orbit/root.raw", "nodecontrol-apps/orbit/root.raw", "guests/bogus/root.raw", "guests/orbit/root.img"} {
		a := approved()
		a.RelativeDisk = path
		if parsed(t, strings.Replace(layout, approved().RelativeDisk, path, 1)).approved(a) {
			t.Fatal("unapproved location")
		}
	}
}
