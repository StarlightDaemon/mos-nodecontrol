// Package vmguard checks a deliberately limited, inactive KVM definition and
// the local resources that an administrator approved for it. Disk staging
// and installation are separate operations. It has no peer client, native
// hook or guest execution path.
package vmguard

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

var ErrDefinition = errors.New("unsupported or ambiguous VM definition")

// Definition keeps identifiers and local paths out of reports and peer
// messages. A recognized layout alone cannot authorize a move.
type Definition struct {
	name, id, disk, bridge, cpu string
	digest, portable            [32]byte
}

func (d Definition) HostCPU() bool    { return d.cpu == "host-passthrough" }
func (d Definition) String() string   { return "[local VM definition]" }
func (d Definition) GoString() string { return d.String() }

// Use a closed schema for this path. The inventory projection intentionally
// ignores some unknown fields, which is unsafe for a registration binding.
// A path or credential in an unsupported element must never reach an error.
type element struct {
	Tag      string
	Attr     map[string]string
	Text     string
	Children []*element
}

func decode(raw string) (*element, error) {
	if len(raw) == 0 || len(raw) > 128<<10 {
		return nil, ErrDefinition
	}
	dec := xml.NewDecoder(strings.NewReader(raw))
	var top *element
	var stack []*element
	count := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrDefinition
		}
		var parent *element
		if len(stack) != 0 {
			parent = stack[len(stack)-1]
		}
		switch x := tok.(type) {
		case xml.StartElement:
			count++
			if x.Name.Space != "" || count > 256 || len(stack) >= 8 || len(x.Attr) > 12 || len(x.Name.Local) > 48 {
				return nil, ErrDefinition
			}
			e := &element{Tag: x.Name.Local, Attr: map[string]string{}}
			if e.Tag == "metadata" {
				if len(stack) != 1 || parent.Tag != "domain" || len(x.Attr) != 0 {
					return nil, ErrDefinition
				}
				stamp, ok := ReadEditMarker(dec)
				if !ok {
					return nil, ErrDefinition
				}
				e.Text = stamp
				parent.Children = append(parent.Children, e)
				count += 3
				if count > 256 {
					return nil, ErrDefinition
				}
				continue
			}
			for _, a := range x.Attr {
				_, duplicate := e.Attr[a.Name.Local]
				if duplicate || a.Name.Space != "" || a.Name.Local == "xmlns" || len(a.Name.Local) > 48 || len(a.Value) > 4096 || a.Value == "" {
					return nil, ErrDefinition
				}
				e.Attr[a.Name.Local] = a.Value
			}
			if parent == nil {
				if top != nil {
					return nil, ErrDefinition
				}
				top = e
			} else {
				parent.Children = append(parent.Children, e)
			}
			stack = append(stack, e)
		case xml.EndElement:
			if parent == nil {
				return nil, ErrDefinition
			}
			if len(parent.Children) != 0 {
				if !whitespace(parent.Text) {
					return nil, ErrDefinition
				}
				parent.Text = ""
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if parent == nil {
				if !whitespace(string(x)) {
					return nil, ErrDefinition
				}
				continue
			}
			if len(parent.Text)+len(x) > 8192 {
				return nil, ErrDefinition
			}
			parent.Text += string(x)
		default:
			return nil, ErrDefinition
		}
	}
	if top == nil || len(stack) != 0 {
		return nil, ErrDefinition
	}
	return top, nil
}

func whitespace(v string) bool { return strings.Trim(v, " \t\r\n") == "" }

func (e *element) one(tag string) *element {
	if e != nil {
		for _, child := range e.Children {
			if child.Tag == tag {
				return child
			}
		}
	}
	return nil
}

// family also checks multiplicity. Every required tag occurs exactly once,
// optional tags at most once, and repeated tags have extra checks below.
func (e *element) family(required, optional, many string) bool {
	if e == nil || e.Text != "" {
		return false
	}
	counts := map[string]int{}
	req, opt, repeat := strings.Fields(required), strings.Fields(optional), strings.Fields(many)
	for _, c := range e.Children {
		counts[c.Tag]++
		if slices.Contains(repeat, c.Tag) {
			continue
		}
		if counts[c.Tag] > 1 || (!slices.Contains(req, c.Tag) && !slices.Contains(opt, c.Tag)) {
			return false
		}
	}
	for _, tag := range req {
		if counts[tag] != 1 {
			return false
		}
	}
	return true
}

// attrs accepts only the listed attributes. An entry without an equals
// sign is required and its value must be checked separately by the caller.
func (e *element) attrs(spec ...string) bool {
	if e == nil || len(e.Attr) != len(spec) {
		return false
	}
	for _, pair := range spec {
		k, want, exact := strings.Cut(pair, "=")
		if value, ok := e.Attr[k]; !ok || (exact && value != want) {
			return false
		}
	}
	return true
}

func (e *element) empty(spec ...string) bool {
	return e.attrs(spec...) && e.Text == "" && len(e.Children) == 0
}
func (e *element) value(spec ...string) string {
	if !e.attrs(spec...) || len(e.Children) != 0 {
		return ""
	}
	return e.Text
}

var (
	vmName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,126}$`)
	machine   = regexp.MustCompile(`^pc-i440fx-[1-9][0-9]?\.[0-9]{1,2}$`)
	model     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,95}$`)
	bridge    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)
	component = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

func number(s string, lo, hi int) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= lo && n <= hi && strconv.Itoa(n) == s
}

func safePath(path string) bool {
	if !filepath.IsAbs(path) || len(path) > 4095 || filepath.Clean(path) != path {
		return false
	}
	for _, c := range strings.Split(path[1:], "/") {
		if !component.MatchString(c) {
			return false
		}
	}
	return true
}

// Parse accepts the inactive XML only. It never opens a path in the XML.
func Parse(raw string) (Definition, error) {
	root, err := decode(raw)
	if err != nil {
		return Definition{}, ErrDefinition
	}
	return parseDefinition(root)
}

func parseDefinition(root *element) (Definition, error) {
	if root.Tag != "domain" || !root.attrs("type=kvm") ||
		!root.family("name uuid memory currentMemory vcpu os features cpu clock on_poweroff on_reboot on_crash devices", "metadata", "") {
		return Definition{}, ErrDefinition
	}
	d := Definition{name: root.one("name").value(), id: root.one("uuid").value()}
	id, err := uuid.Parse(d.id)
	mem := root.one("memory").value("unit=KiB")
	vcpu := root.one("vcpu").value("placement=static")
	if err != nil || id == uuid.Nil || id.String() != d.id || !vmName.MatchString(d.name) ||
		!number(mem, 65536, 1<<30) || root.one("currentMemory").value("unit=KiB") != mem || !number(vcpu, 1, 256) {
		return Definition{}, ErrDefinition
	}
	os := root.one("os")
	if !os.attrs() || !os.family("type boot", "", "") || os.one("type").value("arch=x86_64", "machine") != "hvm" ||
		!machine.MatchString(os.one("type").Attr["machine"]) || !os.one("boot").empty("dev=hd") {
		return Definition{}, ErrDefinition
	}
	f := root.one("features")
	if !f.attrs() || !f.family("acpi apic", "", "") || !f.one("acpi").empty() || !f.one("apic").empty() ||
		root.one("on_poweroff").value() != "destroy" || root.one("on_crash").value() != "destroy" || root.one("on_reboot").value() != "restart" ||
		!validClock(root.one("clock")) || !d.processor(root.one("cpu"), vcpu) || !d.devices(root.one("devices")) {
		return Definition{}, ErrDefinition
	}
	// Canonical encoding removes formatting and attribute order. It retains
	// every accepted device, its order, source, address and guest identity.
	canonical, err := json.Marshal(root)
	if err != nil {
		return Definition{}, ErrDefinition
	}
	d.digest = sha256.Sum256(canonical)
	// Each host records when MOS saved the edit. Bind the time locally,
	// and keep the presence of the edit marker in the portable layout.
	if edit := root.one("metadata"); edit != nil {
		edit.Text = "$edited"
	}
	// Keep guest identity, hardware, MAC and every other setting.
	dev := root.one("devices")
	dev.one("disk").one("source").Attr["file"] = "$disk"
	if nic := dev.one("interface"); nic != nil {
		nic.one("source").Attr["bridge"] = "$bridge"
	}
	portable, err := json.Marshal(root)
	if err != nil {
		return Definition{}, ErrDefinition
	}
	d.portable = sha256.Sum256(portable)
	return d, nil
}

func validClock(c *element) bool {
	if !c.attrs("offset=utc") || !c.family("", "", "timer") {
		return false
	}
	seen := map[string]bool{}
	for _, e := range c.Children {
		name := e.Attr["name"]
		if seen[name] || !(e.empty("name=rtc", "tickpolicy=catchup") || e.empty("name=pit", "tickpolicy=delay") || e.empty("name=hpet", "present=no")) {
			return false
		}
		seen[name] = true
	}
	return true
}

func (d *Definition) processor(cpu *element, n string) bool {
	switch {
	case cpu.attrs("mode=host-passthrough", "check=none", "migratable=on"):
		if !cpu.family("topology", "cache", "") || cpu.one("cache") != nil && !cpu.one("cache").empty("mode=passthrough") {
			return false
		}
		d.cpu = "host-passthrough"
	case cpu.attrs("mode=custom", "match=exact", "check=full"):
		if !cpu.family("model topology", "", "feature") {
			return false
		}
		d.cpu = cpu.one("model").value("fallback=forbid")
		if !NamedCPU(d.cpu) {
			return false
		}
		seen := map[string]bool{}
		for _, e := range cpu.Children {
			if e.Tag != "feature" {
				continue
			}
			feat := e.Attr["name"]
			if !e.empty("policy=require", "name") || !model.MatchString(feat) || seen[feat] {
				return false
			}
			seen[feat] = true
		}
	default:
		return false
	}
	t := cpu.one("topology")
	if !t.empty("sockets", "dies=1", "clusters=1", "cores", "threads") {
		return false
	}
	total := 1
	for _, a := range []string{"sockets", "cores", "threads"} {
		if !number(t.Attr[a], 1, 256) {
			return false
		}
		v, _ := strconv.Atoi(t.Attr[a])
		total *= v
	}
	return strconv.Itoa(total) == n
}

func validMAC(s string) bool {
	mac, e := net.ParseMAC(s)
	return e == nil && len(mac) == 6 && mac.String() == s && mac[0]&1 == 0 && s != "00:00:00:00:00:00"
}
