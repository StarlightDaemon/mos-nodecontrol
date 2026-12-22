package vmcheck

import (
	"context"
	"encoding/xml"
	"math"
	"net"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// These projections are for an interactive local administrator. No XML,
// MAC, path, command line, device serial, password or console URL is returned.
type Disk struct {
	Target   string `json:"target"`
	Format   string `json:"format"`
	Bus      string `json:"bus"`
	Capacity uint64 `json:"capacity_bytes,omitempty"`
}
type NIC struct {
	Bridge string `json:"bridge"`
	Model  string `json:"model"`
}
type Guest struct {
	Name          string   `json:"name"`
	State         string   `json:"state"`
	Mode          string   `json:"mode"`
	Arch          string   `json:"architecture"`
	Machine       string   `json:"machine"`
	CPU           string   `json:"cpu"`
	VCPUs         uint32   `json:"vcpus"`
	MemoryMiB     uint64   `json:"memory_mib"`
	Firmware      string   `json:"firmware"`
	Disks         []Disk   `json:"disks"`
	NICs          []NIC    `json:"nics"`
	Issues        []string `json:"issues"`
	offlineLayout string
	activity      liveActivity
	diskUnknown   bool
	changed       bool
}

type domainDisk struct {
	Type   string `xml:"type,attr"`
	Device string `xml:"device,attr"`
	Driver struct {
		Name string `xml:"name,attr"`
		Type string `xml:"type,attr"`
	} `xml:"driver"`
	Source struct {
		File       string    `xml:"file,attr"`
		Encryption *struct{} `xml:"encryption"`
		Auth       *struct{} `xml:"auth"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
		Bus string `xml:"bus,attr"`
	} `xml:"target"`
	Backing *struct {
		Attributes []xml.Attr `xml:",any,attr"`
		Contents   string     `xml:",innerxml"`
	} `xml:"backingStore"`
	Mirror     *struct{} `xml:"mirror"`
	ReadOnly   *struct{} `xml:"readonly"`
	Shareable  *struct{} `xml:"shareable"`
	Auth       *struct{} `xml:"auth"`
	Encryption *struct{} `xml:"encryption"`
}
type domainNIC struct {
	Type   string `xml:"type,attr"`
	Source struct {
		Bridge string `xml:"bridge,attr"`
	} `xml:"source"`
	MAC struct {
		Address string `xml:"address,attr"`
	} `xml:"mac"`
	Model struct {
		Type string `xml:"type,attr"`
	} `xml:"model"`
	VLAN        *struct{} `xml:"vlan"`
	Filter      *struct{} `xml:"filterref"`
	VirtualPort *struct{} `xml:"virtualport"`
}
type domain struct {
	edited  string   // private timestamp, included in the saved/running comparison
	XMLName xml.Name `xml:"domain"`
	Type    string   `xml:"type,attr"`
	Name    string   `xml:"name"`
	UUID    string   `xml:"uuid"`
	Memory  struct {
		Unit   string `xml:"unit,attr"`
		Amount uint64 `xml:",chardata"`
	} `xml:"memory"`
	VCPUs struct {
		Count     uint32 `xml:",chardata"`
		Placement string `xml:"cpuset,attr"`
	} `xml:"vcpu"`
	CPU struct {
		Mode     string `xml:"mode,attr"`
		Model    string `xml:"model"`
		Features []struct {
			Policy string `xml:"policy,attr"`
			Name   string `xml:"name,attr"`
		} `xml:"feature"`
	} `xml:"cpu"`
	OS struct {
		Firmware string `xml:"firmware,attr"`
		Type     struct {
			Arch    string `xml:"arch,attr"`
			Machine string `xml:"machine,attr"`
			Name    string `xml:",chardata"`
		} `xml:"type"`
		Loader string `xml:"loader"`
		NVRAM  *struct {
			File string `xml:",chardata"`
		} `xml:"nvram"`
		Kernel *struct{} `xml:"kernel"`
		Initrd *struct{} `xml:"initrd"`
	} `xml:"os"`
	CPUConfig      *struct{} `xml:"cputune"`
	NUMA           *struct{} `xml:"numatune"`
	LaunchSecurity *struct{} `xml:"launchSecurity"`
	Devices        struct {
		Disks        []domainDisk `xml:"disk"`
		NICs         []domainNIC  `xml:"interface"`
		TPM          *struct{}    `xml:"tpm"`
		Passthrough  *struct{}    `xml:"hostdev"`
		Share        *struct{}    `xml:"filesystem"`
		SharedMemory *struct{}    `xml:"shmem"`
		Redirection  *struct{}    `xml:"redirdev"`
		Memory       *struct{}    `xml:"memory"`
		VSOCK        *struct{}    `xml:"vsock"`
	} `xml:"devices"`
}

var bridgeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)

func label(s string) string {
	if identifier.MatchString(s) {
		return s
	}
	return "unknown"
}

func (g *Guest) issue(msg string) {
	if !slices.Contains(g.Issues, msg) {
		g.Issues = append(g.Issues, msg)
	}
}

func memoryMiB(n uint64, unit string) uint64 {
	var factor uint64
	switch unit {
	case "bytes", "b":
		factor = 1
	case "", "KiB", "k":
		factor = 1 << 10
	case "MiB", "M":
		factor = 1 << 20
	case "GiB", "G":
		factor = 1 << 30
	default:
		return 0
	}
	if n == 0 || n > math.MaxUint64/factor {
		return 0
	}
	return ((n*factor - 1) >> 20) + 1
}

func inspectDomain(raw, id, name string) (domain, bool) {
	var d domain
	if !decodeXML(raw, &d) || d.UUID != id || d.Name != name ||
		len(d.Devices.Disks) > maxDisks || len(d.Devices.NICs) > maxNICs || len(d.CPU.Features) > 256 {
		return domain{}, false
	}
	// A running disk can have an empty chain terminator where the
	// persistent definition omits the element entirely. Any attribute
	// or non-whitespace content still requires an independent review.
	for i := range d.Devices.Disks {
		b := d.Devices.Disks[i].Backing
		if b != nil && len(b.Attributes) == 0 && strings.TrimSpace(b.Contents) == "" {
			d.Devices.Disks[i].Backing = nil
		}
	}
	return d, true
}

func (g *Guest) definition(d domain) {
	g.MemoryMiB = memoryMiB(d.Memory.Amount, d.Memory.Unit)
	g.VCPUs = d.VCPUs.Count
	g.Machine, g.Arch = label(d.OS.Type.Machine), label(d.OS.Type.Arch)
	if d.Type != "kvm" || d.OS.Type.Name != "hvm" {
		g.issue("A local KVM hardware virtual machine is required.")
	}
	if g.MemoryMiB == 0 || g.VCPUs == 0 || g.Machine == "unknown" || g.Arch == "unknown" {
		g.issue("Architecture, machine, CPU count or memory is unknown.")
	}
	g.CPU = label(d.CPU.Model)
	if d.CPU.Mode == "host-model" || d.CPU.Mode == "host-passthrough" {
		g.CPU = d.CPU.Mode
		g.issue("Host-dependent CPU configuration needs a verified migration baseline.")
	} else if d.CPU.Mode != "custom" || !CPUModel(g.CPU) {
		g.CPU = "unknown"
		g.issue("The guest CPU model cannot be confirmed.")
	}
	if d.CPUConfig != nil || d.NUMA != nil || d.VCPUs.Placement != "" || d.Devices.Memory != nil {
		g.issue("CPU pinning, NUMA or memory devices require a separate placement review.")
	}
	g.Firmware = "BIOS"
	if d.OS.Loader != "" || d.OS.NVRAM != nil || d.OS.Firmware == "efi" {
		g.Firmware = "UEFI or external firmware"
		g.issue("Firmware and writable NVRAM require an independent transfer and restore check.")
	} else if (d.OS.Firmware != "" && d.OS.Firmware != "bios") || d.OS.Type.Arch != "x86_64" {
		g.Firmware = "unknown"
		g.issue("The firmware type needs verification.")
	}
	if d.Devices.TPM != nil || d.LaunchSecurity != nil {
		g.issue("A TPM or confidential guest needs protected state transfer.")
	}
	if d.Devices.Passthrough != nil || d.Devices.Share != nil || d.Devices.SharedMemory != nil || d.Devices.Redirection != nil || d.Devices.VSOCK != nil || d.OS.Kernel != nil || d.OS.Initrd != nil {
		g.issue("A host device, local share or host boot dependency is attached.")
	}
	if len(d.Devices.Disks) == 0 {
		g.issue("No virtual disk was identified.")
	}
	seen := map[string]bool{}
	for _, disk := range d.Devices.Disks {
		target := disk.Target.Dev
		if !diskName.MatchString(target) || seen[target] {
			g.issue("Disk targets are missing, unsupported or duplicated.")
			target = "unknown"
		}
		seen[target] = true
		format := disk.Driver.Type
		if format != "qcow2" && format != "raw" {
			format = "unknown"
		}
		g.Disks = append(g.Disks, Disk{Target: target, Bus: label(disk.Target.Bus), Format: format})
		file := disk.Source.File
		if disk.Type != "file" || disk.Device != "disk" || !filepath.IsAbs(file) || filepath.Clean(file) != file || file == "/" || disk.Driver.Name != "qemu" || format == "unknown" || !slices.Contains([]string{"virtio", "scsi", "sata"}, disk.Target.Bus) {
			g.issue("A disk or attached medium requires an unsupported storage mapping.")
			g.diskUnknown = true
		}
		if disk.Backing != nil || disk.Mirror != nil || disk.Auth != nil || disk.Encryption != nil || disk.Source.Auth != nil || disk.Source.Encryption != nil || disk.Shareable != nil || disk.ReadOnly != nil {
			g.issue("A backing chain, shared disk, mirror or protected disk needs separate handling.")
			g.diskUnknown = true
		}
	}
	seen = map[string]bool{}
	for _, nic := range d.Devices.NICs {
		bridge := nic.Source.Bridge
		if nic.Type != "bridge" || !bridgeName.MatchString(bridge) {
			bridge = "unknown"
			g.issue("Only a named bridge can be compared in this check.")
		}
		if nic.VLAN != nil || nic.Filter != nil || nic.VirtualPort != nil {
			g.issue("VLAN, filter or virtual port policy needs separate verification.")
		}
		mac, err := net.ParseMAC(nic.MAC.Address)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" || seen[mac.String()] {
			g.issue("A network address is missing, duplicated or invalid.")
		}
		seen[mac.String()] = true
		if !identifier.MatchString(nic.Model.Type) {
			g.issue("A network device model is unknown.")
		}
		g.NICs = append(g.NICs, NIC{Bridge: bridge, Model: label(nic.Model.Type)})
	}
}

// Only select known fields. A duplicate, even with the same value, is not
// an independent confirmation.
func field(text, key string) string {
	value := ""
	found := false
	for _, line := range strings.Split(text, "\n") {
		name, x, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) != key {
			continue
		}
		if found {
			return ""
		}
		found = true
		value = strings.TrimSpace(x)
	}
	return value
}

type identity struct{ name, id, state, instance, persistent, autostart, saved string }

func (p Probe) info(ctx context.Context, ref string) (identity, bool) {
	raw, err := p.read(ctx, "dominfo", ref)
	if err != nil {
		return identity{}, false
	}
	i := identity{field(raw, "Name"), field(raw, "UUID"), field(raw, "State"), field(raw, "Id"), field(raw, "Persistent"), field(raw, "Autostart"), field(raw, "Managed save")}
	return i, guestName.MatchString(i.name) && uuidPattern.MatchString(i.id) && i.instance != "" && i.state != ""
}

func (p Probe) Guest(parent context.Context, name string) (Guest, error) {
	if !guestName.MatchString(name) {
		return Guest{}, ErrGuest
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	names, err := p.Names(ctx)
	if err != nil || !slices.Contains(names, name) {
		return Guest{}, ErrGuest
	}
	info, ok := p.info(ctx, name)
	if !ok || info.name != name {
		return Guest{}, ErrGuest
	}
	g := Guest{Name: name, State: "unknown", Mode: "blocked", Disks: []Disk{}, NICs: []NIC{}, Issues: []string{}}
	switch info.state {
	case "running":
		g.State, g.Mode = "running", "live"
	case "shut off":
		g.State, g.Mode = "stopped", "offline"
	default:
		g.issue("Only running and cleanly stopped guests have a planned transfer mode.")
	}
	if info.persistent != "yes" {
		g.issue("A persistent definition could not be proved.")
	}
	if info.autostart != "disable" && info.autostart != "no" {
		g.issue("Autostart must be disabled and verified before transfer.")
	}
	if info.saved != "no" {
		g.issue("Managed-save state is present or could not be excluded.")
	}
	raw, err := p.read(ctx, "dumpxml", info.id, "--inactive")
	if err != nil {
		return Guest{}, ErrGuest
	}
	d, ok := inspectDomain(raw, info.id, name)
	if !ok {
		return Guest{}, ErrGuest
	}
	g.definition(d)
	// Check the entire saved definition against the restricted offline
	// layout. Inventory never opens a path supplied by the definition.
	if g.State == "stopped" {
		layout, err := vmguard.Parse(raw)
		switch {
		case err != nil:
			g.offlineLayout = "unsupported"
		case layout.HostCPU():
			g.offlineLayout = "host"
		default:
			g.offlineLayout = "named"
		}
	}
	if g.State == "running" {
		live, err := p.read(ctx, "dumpxml", info.id)
		active, ok := inspectDomain(live, info.id, name)
		if err != nil || !ok {
			return Guest{}, ErrGuest
		}
		disks := g.Disks
		if !reflect.DeepEqual(d, active) {
			g.issue("The running definition differs from the saved definition. Review both before moving.")
			g.changed = true
			disks = nil
		}
		g.activity = p.activity(ctx, info.id, info.instance, disks)
	}
	for i, disk := range g.Disks {
		if disk.Target == "unknown" {
			continue
		}
		raw, err := p.read(ctx, "domblkinfo", info.id, disk.Target)
		capacity, e := strconv.ParseUint(field(raw, "Capacity"), 10, 64)
		if err != nil || e != nil || capacity == 0 || capacity > 1<<53-1 {
			g.issue("A disk capacity could not be confirmed.")
			continue
		}
		g.Disks[i].Capacity = capacity
	}
	for _, cmd := range []string{"snapshot-list", "checkpoint-list"} {
		list, err := p.read(ctx, cmd, info.id, "--name")
		if err != nil || list != "" {
			g.issue("Snapshots or checkpoints exist or could not be ruled out.")
		}
	}
	if after, ok := p.info(ctx, info.id); !ok || after != info || ctx.Err() != nil {
		return Guest{}, ErrGuest
	}
	return g, nil
}
