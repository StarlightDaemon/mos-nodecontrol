package control

import "slices"

// A move can describe the missing resource. It cannot select hardware,
// request a host change, or include the destination's private review.
type hostNeeds struct {
	Network     bool            `json:"network,omitempty"`
	Segment     *networkSegment `json:"segment,omitempty"`
	Pool        bool            `json:"pool,omitempty"`
	RequiredMiB uint64          `json:"required_mib,omitempty"`
}

func destinationNeeds(p MovePlan, f planFacts) *hostNeeds {
	n := hostNeeds{
		Network: p.Kind == "lxc" && slices.Contains(f.Reasons, "network mapping unavailable"),
		Pool: f.StorageIssue || slices.Contains(f.Reasons, "mounted ext4 destination pool required") ||
			(p.ArchiveMiB != nil && p.ExpandedMiB != nil && slices.Contains(f.Reasons, "insufficient or unknown staging space")),
	}
	if !n.Network && !n.Pool {
		return nil
	}
	if n.Network && p.Network != nil {
		n.Segment = &p.Network.Segment
	}
	if n.Pool && p.ArchiveMiB != nil && p.ExpandedMiB != nil && *p.ArchiveMiB > 0 && *p.ArchiveMiB <= 1<<30 && *p.ExpandedMiB > 0 && *p.ExpandedMiB <= 1<<30 {
		n.RequiredMiB = *p.ArchiveMiB + *p.ExpandedMiB
	}
	return &n
}
