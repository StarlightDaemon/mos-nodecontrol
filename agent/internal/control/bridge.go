package control

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// An administrator at each end identifies the same layer-2 network. The
// device name, addresses and topology belong to that server alone. Matching
// MTU and VLAN are necessary checks, not evidence of switch configuration.
type networkSegment struct {
	Label string `json:"label"`
	MTU   int    `json:"mtu"`
	VLAN  int    `json:"vlan"`
}

var (
	bridgeName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)
	segmentName    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	vlanID         = regexp.MustCompile(`\bVID:\s*([0-9]{1,4})\b`)
	vlanDevice     = regexp.MustCompile(`(?m)^\s*Device:\s*([A-Za-z0-9_.-]+)\s*$`)
	errBridgeLink  = errors.New("the bridge and its uplink must be up with carrier, a stable Ethernet identity and compatible MTU")
	errBridgePorts = errors.New("choose a Linux bridge with one forwarding Ethernet uplink or one tagged uplink on a physical port")
)

func (n networkSegment) valid() bool {
	return segmentName.MatchString(n.Label) && n.MTU >= 576 && n.MTU <= 65535 && n.VLAN >= 0 && n.VLAN < 4095
}

type bridgeInfo struct {
	Name        string `json:"name"`
	Uplink      string `json:"uplink,omitempty"`
	VLAN        int    `json:"vlan"`
	MTU         int    `json:"mtu"`
	fingerprint string
}

func sysValue(dir, key string) string {
	raw, err := readSmall(filepath.Join(dir, key), int64(os.Getpagesize()))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func sysInt(dir, key string) int {
	n, err := strconv.Atoi(sysValue(dir, key))
	if err != nil {
		return -1
	}
	return n
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func absentPath(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// Include the interface identity in the local approval. A replaced device
// requires the administrator to check its wiring again.
func linkIdentity(dir string, mtu int) (string, error) {
	flags, err := strconv.ParseUint(sysValue(dir, "flags"), 0, 32)
	mac := sysValue(dir, "address")
	index, link := sysInt(dir, "ifindex"), sysInt(dir, "iflink")
	size := sysInt(dir, "mtu")
	if err != nil || flags&1 == 0 || flags&8 != 0 || sysInt(dir, "type") != 1 || sysInt(dir, "carrier") != 1 ||
		!validMAC(mac) || mac == "00:00:00:00:00:00" || index < 1 || link < 1 || size < mtu || size > 65535 {
		return "", errBridgeLink
	}
	return fmt.Sprintf("%s/%s/%d/%d/%d", filepath.Base(dir), mac, index, link, size), nil
}

// Workload veth pairs can appear and disappear. Do not count these as an
// uplink or let their changing identities invalidate the administrator's
// approval. Unknown, bonded, nested or multiple uplinks remain unsupported.
func guestPort(dir string) bool {
	if !strings.HasPrefix(filepath.Base(dir), "veth") || !absentPath(filepath.Join(dir, "device")) {
		return false
	}
	idx, link := sysInt(dir, "ifindex"), sysInt(dir, "iflink")
	entries, err := os.ReadDir(dir)
	if err != nil || idx < 1 || link < 1 || idx == link {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "lower_") {
			return false
		}
	}
	return true
}

func (s *Service) inspectBridge(name string) (bridgeInfo, error) {
	info := bridgeInfo{Name: name}
	if !bridgeName.MatchString(name) {
		return info, errBridgePorts
	}
	root := s.root(s.hooks().net, "/sys/class/net")
	dir := filepath.Join(root, name)
	if !isDirectory(filepath.Join(dir, "bridge")) || sysValue(dir, "bridge/vlan_filtering") != "0" || !absentPath(filepath.Join(dir, "master")) {
		return info, errors.New("choose a Linux bridge without a master or per-port VLAN filtering")
	}
	info.MTU = sysInt(dir, "mtu")
	bridge, err := linkIdentity(dir, info.MTU)
	if err != nil || info.MTU < 576 || sysInt(dir, "iflink") != sysInt(dir, "ifindex") {
		return info, errBridgeLink
	}
	ports, err := os.ReadDir(filepath.Join(dir, "brif"))
	if err != nil || len(ports) > 4096 {
		return info, errBridgePorts
	}
	for _, port := range ports {
		if !bridgeName.MatchString(port.Name()) {
			return info, errBridgePorts
		}
		uplink := filepath.Join(root, port.Name())
		if guestPort(uplink) {
			continue
		}
		if info.Uplink != "" || sysInt(uplink, "master/ifindex") != sysInt(dir, "ifindex") || sysInt(uplink, "brport/state") != 3 {
			return info, errBridgePorts
		}
		identity, err := linkIdentity(uplink, info.MTU)
		if err != nil {
			return info, err
		}
		info.Uplink = port.Name()
		physical := uplink
		if !isDirectory(filepath.Join(uplink, "device")) {
			raw, err := readSmall(filepath.Join(s.root(s.hooks().proc, "/proc"), "net", "vlan", port.Name()), 64<<10)
			if err != nil {
				return info, errBridgePorts
			}
			tag, device := vlanID.FindSubmatch(raw), vlanDevice.FindSubmatch(raw)
			if len(tag) != 2 || len(device) != 2 || !bridgeName.Match(device[1]) {
				return info, errBridgePorts
			}
			info.VLAN, _ = strconv.Atoi(string(tag[1]))
			physical = filepath.Join(root, string(device[1]))
			if info.VLAN < 1 || info.VLAN >= 4095 || !isDirectory(filepath.Join(physical, "device")) ||
				sysInt(uplink, "iflink") != sysInt(physical, "ifindex") || !absentPath(filepath.Join(physical, "master")) {
				return info, errBridgePorts
			}
			lower, err := linkIdentity(physical, info.MTU)
			if err != nil {
				return info, err
			}
			identity += "/" + lower
		}
		if sysInt(physical, "ifindex") != sysInt(physical, "iflink") {
			return info, errBridgePorts
		}
		info.fingerprint = definitionHash([]byte(fmt.Sprintf("%s/%s/%d", bridge, identity, info.VLAN)))
	}
	if info.Uplink == "" {
		return info, errBridgePorts
	}
	return info, nil
}
