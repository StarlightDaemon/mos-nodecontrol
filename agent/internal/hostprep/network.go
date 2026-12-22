package hostprep

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
)

// These local observations explain blockers. They never establish that
// management, storage, migration or other workloads can lose this port.
type savedPort uint8

const (
	portUnchecked savedPort = iota // separate provider supplied its own facts
	portUnknown
	portMismatch
	portDisabled
	portMember
	portConfigured
	portCollision
	portPlain
)

// The MOS settings list operation can reconcile and write interfaces.
// Use the protected, read-only file reader. Never send the configuration
// to a client, include it in an approval or save it in a task.
func (s Survey) portSettings() ([]byte, error) {
	if s.network != nil {
		return s.network()
	}
	if s.sys != "" || s.run != nil || s.registry != nil || s.mount != nil {
		return nil, ErrSurvey
	}
	return readRegistration("/boot/config/network.json", 0)
}

func (s Survey) observePort(ctx context.Context, n Network) (*Link, error) {
	raw, readErr := s.portSettings()
	before := bytes.Clone(raw)
	l, err := s.inspectLink(ctx, n)
	if err != nil || ctx.Err() != nil {
		return nil, ErrSurvey
	}
	if readErr != nil {
		l.saved = portUnknown
		return l, nil
	}
	again, err := s.inspectLink(ctx, n)
	if err != nil || again == nil || *again != *l || ctx.Err() != nil {
		return nil, ErrSurvey
	}
	after, err := s.portSettings()
	if err != nil || !bytes.Equal(before, after) || ctx.Err() != nil {
		return nil, ErrSurvey
	}
	l.saved = classifyPort(before, n, l)
	return l, nil
}

// Keep exactly one physical identity and account for every saved
// membership, including disabled bridges and bonds. Only a plain Ethernet
// record with explicit empty address and VLAN lists can be a candidate.
func classifyPort(raw []byte, n Network, l *Link) savedPort {
	if len(raw) > maxOutput || !jsoncheck.UniqueKeys(raw) || l == nil || l.Name != n.Port || !validMAC(l.MAC) {
		return portUnknown
	}
	var config fields
	var rows []fields
	if json.Unmarshal(raw, &config) != nil || json.Unmarshal(config["interfaces"], &rows) != nil || len(rows) == 0 || len(rows) > 256 {
		return portUnknown
	}
	var selected fields
	seen := make(map[string]bool)
	member, collision, mismatch := false, false, false
	for _, row := range rows {
		name := row.text("name")
		key := strings.ToLower(name)
		if !portName.MatchString(name) || seen[key] {
			return portUnknown
		}
		seen[key] = true
		if strings.EqualFold(name, n.Bridge) {
			collision = true
		}
		switch row.text("type") {
		case "ethernet", "bridged", "bridge", "bond", "bonded":
		default:
			return portUnknown
		}
		var members []string
		if json.Unmarshal(row["interfaces"], &members) != nil || members == nil || len(members) > 256 {
			return portUnknown
		}
		for _, m := range members {
			if strings.EqualFold(m, n.Port) {
				member = true
			}
			if strings.EqualFold(m, n.Bridge) {
				collision = true
			}
			if !portName.MatchString(m) {
				return portUnknown
			}
		}
		mac := strings.ToLower(row.text("mac"))
		if name == n.Port {
			selected = row
			if mac != l.MAC || !emptySetting(row["hw_addr"]) {
				mismatch = true
			}
		} else if mac == l.MAC || strings.EqualFold(row.text("hw_addr"), l.MAC) {
			mismatch = true
		}
	}
	if selected == nil || mismatch {
		return portMismatch
	}
	status := selected.text("status")
	switch status {
	case "disabled", "orphan":
		return portDisabled
	case "enabled":
	case "":
		// The boot template can lack both status and a VLAN list.
		// Still report affirmative assignments. Missing fields never
		// establish a spare port, even on a host that defaults to enabled.
		if _, present := selected["status"]; present {
			return portUnknown
		}
	default:
		return portUnknown
	}
	if member || selected.text("type") != "ethernet" {
		return portMember
	}
	if !selected.only("name", "mac", "label", "type", "mode", "interfaces", "ipv4", "ipv6", "vlans", "mtu", "hw_addr", "status") ||
		!emptySetting(selected["mode"]) {
		return portUnknown
	}
	for _, key := range []string{"interfaces", "ipv4", "ipv6", "vlans"} {
		var entries []json.RawMessage
		if json.Unmarshal(selected[key], &entries) != nil || entries == nil {
			return portUnknown
		}
		if len(entries) != 0 {
			return portConfigured
		}
	}
	if data := selected["mtu"]; !emptySetting(data) {
		var mtu int
		if json.Unmarshal(data, &mtu) != nil || mtu != l.MTU {
			return portMismatch
		}
	}
	if collision {
		return portCollision
	}
	if status != "enabled" {
		return portUnknown
	}
	return portPlain
}

func emptySetting(v json.RawMessage) bool {
	return v == nil || string(v) == "null"
}

func (v *Preview) savedPort(n Network, l *Link) string {
	if l.saved == portUnchecked {
		return ""
	}
	const keep = "Leave this port and its current connections unchanged."
	why := ""
	switch l.saved {
	case portMismatch:
		why = "The saved port identity or MTU does not match the current interface. Check the port in MOS."
	case portDisabled:
		why = "MOS lists this port as disabled or missing. Check the hardware and settings first."
	case portMember:
		why = "MOS already assigns this port to a bridge, bond or another role. Choose a spare port."
	case portConfigured:
		why = "MOS has saved addresses, VLANs or other assignments for this port. Choose a spare port."
	case portCollision:
		why = "MOS already uses the requested bridge name. Check the existing network mapping."
	case portPlain:
		v.Before += " MOS lists this as an Ethernet port without addresses, VLANs, bridges or bonds."
	default:
		why = "The saved MOS assignment for this port could not be verified."
	}
	if !l.Unassigned {
		v.Before += " Live addresses, routes or attachments are present or could not be ruled out."
		if why == "" {
			why = "Choose a spare port with no live assignments."
		}
	}
	if why != "" {
		v.After = keep
		v.Impact = "This check changes no settings and moves no workload."
		v.Recovery = "Review the existing network in MOS. Do not disconnect a port to clear this warning."
		return why
	}
	if n.VLAN != 0 {
		return "MOS must retain the tagged interface as a bridge member. This layout has not been verified. Do not replace it with an untagged connection."
	}
	return ""
}
