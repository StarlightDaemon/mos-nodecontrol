package vmcheck

import "slices"

// Observation reports conditions for planning. It is never a migration
// permit. Even identical hosts still need ownership and transport evidence.
type Observation struct {
	Subject string `json:"subject"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

func Compare(g Guest, source, other Host) []Observation {
	var findings []Observation
	check := func(subject, status, detail string) {
		findings = append(findings, Observation{subject, status, detail})
	}
	for _, item := range []struct {
		side string
		host Host
	}{{"Source", source}, {"Destination", other}} {
		h := item.host
		switch {
		case !h.Socket:
			check(item.side, "unknown", "No local system libvirt socket was found. Check virtualization in MOS.")
		case !h.Valid() || !h.Probed:
			check(item.side, "unknown", "Could not read local KVM capabilities.")
		case !h.KVM || len(h.Machines) == 0:
			check(item.side, "blocked", "KVM or a supported local machine type is missing.")
		case h.Architecture != g.Arch || !slices.Contains(h.Machines, g.Machine):
			check(item.side, "blocked", "Guest architecture or exact machine type is missing.")
		default:
			check(item.side, "observed", "KVM and the exact guest machine type were reported.")
		}
	}
	for _, note := range g.Issues {
		check("Guest", "blocked", note)
	}
	switch g.offlineLayout {
	case "host":
		check("Offline layout", "blocked", "The single raw disk layout is recognized. This guest uses the host CPU directly. A portable CPU configuration still needs verification.")
	case "named":
		check("Offline layout", "observed", "The saved definition has a recognized single raw disk layout and a named CPU. Disk identity, permissions and CPU compatibility still need verification.")
	case "unsupported":
		check("Offline layout", "blocked", "The full saved definition falls outside the limited offline profile. Check the machine, CPU, devices and disk format.")
	}
	if g.Mode == "live" {
		g.activity.findings(check)
		switch {
		case !source.Valid() || !other.Valid() || !source.Probed || !other.Probed:
			check("Live transfer", "unknown", "Both hosts must report live migration capabilities.")
		case !other.Live || !source.Live:
			check("Live transfer", "blocked", "Both hypervisors must advertise live migration. No automatic shutdown.")
		default:
			check("Live transfer", "observed", "Both hypervisors advertise live migration. Continuity is untested.")
		}
		check("Encrypted transport", "unverified", "Prove authenticated encryption for RAM, device state and disk traffic before a live move.")
	} else if g.Mode == "offline" {
		check("Stopped guest", "observed", "Keep the guest stopped on the destination until an administrator starts it.")
	} else {
		check("Runtime", "blocked", "No transfer mode is available for this state.")
	}
	if source.CPU != "" && other.CPU != "" && source.CPU != other.CPU {
		check("CPU", "unverified", "Host CPU models differ. A common guest CPU baseline and feature check are required.")
	} else if source.FeatureCount > 0 && other.FeatureCount > 0 && source.FeatureCount != other.FeatureCount {
		check("CPU", "unverified", "The host model names match, but the hosts list different numbers of CPU features. Check a common guest CPU model.")
	} else {
		check("CPU", "unverified", "Host model names cannot prove that the destination supports every guest CPU feature.")
	}
	check("Storage", "unverified", "Verify disk backing chains, sidecars, capacity, writer locks and destination mappings.")
	if g.NICs != nil && len(g.NICs) == 0 {
		check("Network", "observed", "The saved VM has no network adapters. Preserve this isolation on the destination.")
	} else {
		check("Network", "unverified", "Verify bridge mappings, VLANs, MTU, address conflicts and connectivity.")
	}
	check("Ownership", "blocked", "VM start protection and recovery have not been qualified. VM moves are disabled.")
	return findings
}
