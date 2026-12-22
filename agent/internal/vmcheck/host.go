package vmcheck

import (
	"context"
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// Host is the only capability record sent to a linked controller. Exclude
// host UUIDs, paths, topology, guest lists and libvirt's original output.
type Host struct {
	KVM          bool     `json:"kvm"`
	Socket       bool     `json:"socket"`
	Probed       bool     `json:"probed"`
	Architecture string   `json:"architecture,omitempty"`
	CPU          string   `json:"cpu,omitempty"`
	FeatureCount int      `json:"cpu_feature_count,omitempty"`
	Libvirt      string   `json:"libvirt,omitempty"`
	QEMU         string   `json:"qemu,omitempty"`
	Machines     []string `json:"machines,omitempty"`
	Live         bool     `json:"live"`
}

type machine struct {
	Name      string `xml:",chardata"`
	Canonical string `xml:"canonical,attr"`
}
type capabilities struct {
	XMLName xml.Name `xml:"capabilities"`
	Host    struct {
		CPU struct {
			Arch     string `xml:"arch"`
			Model    string `xml:"model"`
			Features []struct {
				Name string `xml:"name,attr"`
			} `xml:"feature"`
		} `xml:"cpu"`
		Live *struct{} `xml:"migration_features>live"`
	} `xml:"host"`
	Guests []struct {
		OS   string `xml:"os_type"`
		Arch struct {
			Name     string    `xml:"name,attr"`
			Machines []machine `xml:"machine"`
			Domains  []struct {
				Type     string    `xml:"type,attr"`
				Machines []machine `xml:"machine"`
			} `xml:"domain"`
		} `xml:"arch"`
	} `xml:"guest"`
}

// Reject extra roots, directives, deeply nested or excessive XML, namespace
// extensions and duplicate attributes before decoding the narrow projection.
func decodeXML(raw string, out any) bool {
	if len(raw) == 0 || len(raw) > maxOutput {
		return false
	}
	d := xml.NewDecoder(strings.NewReader(raw))
	roots, depth := 0, 0
	var edited string
	// encoding/xml normally lets the last matching child win. Reject
	// ambiguous identity and attachment fields before decoding them.
	var parents [32]string
	var children [32]map[string]bool
	for i := 0; i < 65536; i++ {
		token, err := d.Token()
		if err == io.EOF {
			if depth != 0 || roots != 1 || xml.Unmarshal([]byte(raw), out) != nil {
				return false
			}
			if guest, ok := out.(*domain); ok {
				guest.edited = edited
			}
			return true
		}
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case xml.Directive:
			return false
		case xml.ProcInst:
			if i != 0 || v.Target != "xml" {
				return false
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(v)) != "" {
				return false
			}
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
			if roots > 1 || depth > 32 || v.Name.Space != "" || len(v.Attr) > 48 {
				return false
			}
			if v.Name.Local == "metadata" {
				if _, guest := out.(*domain); !guest || depth != 2 || parents[0] != "domain" || len(v.Attr) != 0 || edited != "" {
					return false
				}
				value, ok := vmguard.ReadEditMarker(d)
				if !ok {
					return false
				}
				edited = value
				depth--
				continue
			}
			if depth > 1 {
				parent, key := parents[depth-2], v.Name.Local
				if uniqueChild(parent, key) {
					if children[depth-2] == nil {
						children[depth-2] = make(map[string]bool)
					}
					if children[depth-2][key] {
						return false
					}
					children[depth-2][key] = true
				}
			}
			parents[depth-1] = v.Name.Local
			children[depth-1] = nil
			for i, a := range v.Attr {
				if a.Name.Space != "" && a.Name.Space != "xmlns" {
					return false
				}
				for _, prior := range v.Attr[:i] {
					if prior.Name == a.Name {
						return false
					}
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return false
}

func uniqueChild(parent, child string) bool {
	switch parent {
	case "domain":
		return slices.Contains([]string{"uuid", "name", "memory", "vcpu", "cpu", "os", "devices"}, child)
	case "os":
		return slices.Contains([]string{"type", "nvram", "loader"}, child)
	case "disk":
		return slices.Contains([]string{"source", "target", "driver", "backingStore"}, child)
	case "interface":
		return slices.Contains([]string{"source", "model", "mac"}, child)
	case "host":
		return child == "cpu" || child == "migration_features"
	case "cpu":
		return child == "arch" || child == "model"
	}
	return false
}

var numericVersion = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,7}$`)

func readVersion(raw, prefix string) string {
	for _, line := range strings.Split(raw, "\n") {
		if x, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			v := strings.TrimSpace(x)
			if numericVersion.MatchString(v) {
				return v
			}
		}
	}
	return ""
}

func (p Probe) Host(parent context.Context) Host {
	kvm, socket := p.platform()
	h := Host{KVM: kvm, Socket: socket}
	if !socket {
		return h
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	raw, err := p.read(ctx, "capabilities")
	var caps capabilities
	if err != nil || !decodeXML(raw, &caps) || !identifier.MatchString(caps.Host.CPU.Arch) {
		return h
	}
	h.Architecture = caps.Host.CPU.Arch
	if identifier.MatchString(caps.Host.CPU.Model) {
		h.CPU = caps.Host.CPU.Model
		// Report only a count. Equal sizes cannot show feature equality.
		features := caps.Host.CPU.Features
		if len(features) <= maxCPUFeatures {
			seen := make(map[string]bool, len(features))
			for _, f := range features {
				if !identifier.MatchString(f.Name) || seen[f.Name] {
					break
				}
				seen[f.Name] = true
			}
			if len(seen) == len(features) {
				h.FeatureCount = len(features)
			}
		}
	}
	h.Live = caps.Host.Live != nil
	available := map[string]bool{}
	for _, g := range caps.Guests {
		if g.OS != "hvm" || g.Arch.Name != h.Architecture {
			continue
		}
		for _, d := range g.Arch.Domains {
			if d.Type != "kvm" {
				continue
			}
			types := d.Machines
			if len(types) == 0 {
				types = g.Arch.Machines
			}
			for _, m := range types {
				// Only compare canonical types. The same alias can refer to
				// different machine versions on the two hosts.
				name := m.Canonical
				if name == "" {
					name = strings.TrimSpace(m.Name)
				}
				if identifier.MatchString(name) {
					available[name] = true
				}
				if len(available) > maxMachines {
					return Host{KVM: kvm, Socket: socket}
				}
			}
		}
	}
	for name := range available {
		h.Machines = append(h.Machines, name)
	}
	slices.Sort(h.Machines)
	if v, err := p.read(ctx, "version", "--daemon"); err == nil {
		h.Libvirt = readVersion(v, "Running against daemon:")
		h.QEMU = readVersion(v, "Running hypervisor: QEMU")
	}
	h.Probed = true
	return h
}

// Valid limits the response from a signed but independently administered
// peer. Never reflect its free-form strings into a local diagnostic.
func (h Host) Valid() bool {
	if (h.Probed && !h.Socket) || (h.Probed && !identifier.MatchString(h.Architecture)) || len(h.Machines) > maxMachines {
		return false
	}
	if !h.Probed && (h.Live || h.CPU != "" || h.Architecture != "" || h.QEMU != "" || h.Libvirt != "" || len(h.Machines) > 0) {
		return false
	}
	if h.CPU != "" && !identifier.MatchString(h.CPU) {
		return false
	}
	if h.FeatureCount < 0 || h.FeatureCount > maxCPUFeatures || (h.FeatureCount != 0 && h.CPU == "") {
		return false
	}
	for _, v := range []string{h.Libvirt, h.QEMU} {
		if v != "" && !numericVersion.MatchString(v) {
			return false
		}
	}
	for i, name := range h.Machines {
		if !identifier.MatchString(name) || (i > 0 && name <= h.Machines[i-1]) {
			return false
		}
	}
	return true
}
