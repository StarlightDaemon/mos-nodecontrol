package vmguard

import "regexp"

var pciSlot = regexp.MustCompile(`^0x(0[1-9a-f]|1[0-9a-f])$`)

type addresses map[string]bool

func (a addresses) reserve(e *element, kind string) bool {
	if e == nil {
		return false
	}
	var key string
	switch kind {
	case "pci":
		if !e.empty("type=pci", "domain=0x0000", "bus=0x00", "slot", "function=0x0") || !pciSlot.MatchString(e.Attr["slot"]) {
			return false
		}
		key = "pci/" + e.Attr["slot"]
	case "usb":
		if !e.empty("type=usb", "bus=0", "port") || !number(e.Attr["port"], 1, 15) {
			return false
		}
		key = "usb/" + e.Attr["port"]
	default:
		return false
	}
	if a[key] {
		return false
	}
	a[key] = true
	return true
}

func (d *Definition) devices(dev *element) bool {
	if !dev.attrs() || !dev.family("emulator disk", "interface serial console audio memballoon", "controller input") ||
		dev.one("emulator").value() != "/usr/bin/qemu-system-x86_64" {
		return false
	}
	used := addresses{}
	disk := dev.one("disk")
	if !disk.attrs("type=file", "device=disk") || !disk.family("driver source target address", "", "") ||
		!disk.one("driver").empty("name=qemu", "type=raw", "cache=writeback", "discard=unmap") ||
		!disk.one("target").empty("bus=virtio", "dev=vda") || !disk.one("source").empty("file") ||
		!used.reserve(disk.one("address"), "pci") {
		return false
	}
	d.disk = disk.one("source").Attr["file"]
	if !safePath(d.disk) {
		return false
	}
	if nic := dev.one("interface"); nic != nil {
		if !nic.attrs("type=bridge") || !nic.family("mac source model address", "", "") ||
			!nic.one("model").empty("type=virtio") || !nic.one("mac").empty("address") ||
			!validMAC(nic.one("mac").Attr["address"]) || !nic.one("source").empty("bridge") ||
			!used.reserve(nic.one("address"), "pci") {
			return false
		}
		d.bridge = nic.one("source").Attr["bridge"]
		if !bridge.MatchString(d.bridge) || d.bridge == "lo" {
			return false
		}
	}
	if m := dev.one("memballoon"); m != nil && (!m.attrs("model=virtio") || !m.family("address", "", "") || !used.reserve(m.one("address"), "pci")) {
		return false
	}
	if a := dev.one("audio"); a != nil && !a.empty("id=1", "type=none") {
		return false
	}
	serial, console := dev.one("serial"), dev.one("console")
	if serial != nil || console != nil {
		if !serial.attrs("type=pty") || !serial.family("target", "", "") || !console.attrs("type=pty") ||
			!console.family("target", "", "") || !console.one("target").empty("type=serial", "port=0") {
			return false
		}
		t := serial.one("target")
		if !t.attrs("type=isa-serial", "port=0") || !t.family("model", "", "") || !t.one("model").empty("name=isa-serial") {
			return false
		}
	}
	var pci, usb, hasUSBInput bool
	inputs := map[string]bool{}
	for _, e := range dev.Children {
		switch e.Tag {
		case "controller":
			switch {
			case !pci && e.empty("type=pci", "index=0", "model=pci-root"):
				pci = true
			case !usb && e.attrs("type=usb", "index=0", "model=qemu-xhci", "ports=15") && e.family("address", "", "") && used.reserve(e.one("address"), "pci"):
				usb = true
			default:
				return false
			}
		case "input":
			key := e.Attr["bus"] + "/" + e.Attr["type"]
			if !e.attrs("type", "bus") || inputs[key] {
				return false
			}
			inputs[key] = true
			switch key {
			case "ps2/keyboard", "ps2/mouse":
				if !e.empty("type", "bus") {
					return false
				}
			case "usb/keyboard", "usb/tablet":
				hasUSBInput = true
				if !e.family("address", "", "") || !used.reserve(e.one("address"), "usb") {
					return false
				}
			default:
				return false
			}
		}
	}
	return pci && (!hasUSBInput || usb)
}
