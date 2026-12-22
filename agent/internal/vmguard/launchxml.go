package vmguard

import (
	"fmt"
	"slices"
	"strconv"
)

// Libvirt gives the guest an active ID before invoking the prepare hook.
// Parse the same closed definition as registration. Only the later start
// callback may include these specific hypervisor-generated annotations.
// Never return a rewritten definition to libvirt.
func parseLaunch(raw string, start bool, uid, gid uint32) (Definition, string, error) {
	root, err := decode(raw)
	if err != nil || root.Tag != "domain" || !root.attrs("type=kvm", "id") || !number(root.Attr["id"], 1, 1<<31-1) {
		return Definition{}, "", ErrDefinition
	}
	return parseInvocation(root, start, uid, gid)
}

func parseInvocation(root *element, start bool, uid, gid uint32) (Definition, string, error) {
	id := root.Attr["id"]
	delete(root.Attr, "id")
	if start && !stripRuntime(root, uid, gid) {
		return Definition{}, "", ErrDefinition
	}
	d, err := parseDefinition(root)
	if err != nil || d.bridge != "" {
		return Definition{}, "", ErrDefinition
	}
	return d, id, nil
}

// Remove one already validated annotation. Reject hidden duplicates. Keep
// the same empty children representation used for an inactive leaf.
func removeGenerated(e *element, tag string) bool {
	found := false
	for i := len(e.Children) - 1; i >= 0; i-- {
		if e.Children[i].Tag != tag {
			continue
		}
		if found {
			return false
		}
		found = true
		e.Children = slices.Delete(e.Children, i, i+1)
	}
	if len(e.Children) == 0 {
		e.Children = nil
	}
	return found
}

func stripRuntime(root *element, uid, gid uint32) bool {
	if uid == 0 || uid >= 65534 || gid == 0 || gid >= 65534 {
		return false
	}
	if r := root.one("resource"); r != nil {
		if !r.attrs() || !r.family("partition", "", "") || r.one("partition").value() != "/machine" || !removeGenerated(root, "resource") {
			return false
		}
	}
	if s := root.one("seclabel"); s != nil {
		label := fmt.Sprintf("+%d:+%d", uid, gid)
		if !s.attrs("type=dynamic", "model=dac", "relabel=yes") || !s.family("label imagelabel", "", "") ||
			s.one("label").value() != label || s.one("imagelabel").value() != label || !removeGenerated(root, "seclabel") {
			return false
		}
	}
	dev := root.one("devices")
	if dev == nil {
		return false
	}
	input := 0
	for _, e := range dev.Children {
		alias := ""
		switch e.Tag {
		case "disk":
			alias = "virtio-disk0"
			if b := e.one("backingStore"); b != nil && (!b.empty() || !removeGenerated(e, "backingStore")) {
				return false
			}
			if s := e.one("source"); s != nil && s.Attr["index"] == "1" {
				delete(s.Attr, "index")
			}
		case "controller":
			switch e.Attr["type"] {
			case "pci":
				alias = "pci.0"
			case "usb":
				alias = "usb"
			}
		case "input":
			alias = "input" + strconv.Itoa(input)
			input++
		case "serial", "console":
			alias = "serial0"
		case "memballoon":
			alias = "balloon0"
		}
		if a := e.one("alias"); a != nil {
			if alias == "" || !a.empty("name="+alias) || !removeGenerated(e, "alias") {
				return false
			}
		}
	}
	// In particular, never strip an actual device path, serial source, tty,
	// alternate storage, command line, interface or access override.
	return true
}
