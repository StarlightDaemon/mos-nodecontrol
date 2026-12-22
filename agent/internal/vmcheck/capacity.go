package vmcheck

import (
	"fmt"
	"math"
)

// Available travels only in the signed inventory reply. The destination
// supplies two independent figures rounded down to whole MiB. A missing
// value means the measurement was unavailable. Zero means it was full.
type Available struct {
	MemoryMiB *uint64 `json:"memory_mib,omitempty"`
	PoolMiB   *uint64 `json:"pool_mib,omitempty"`
}

func (a Available) Valid() bool {
	return (a.MemoryMiB == nil || *a.MemoryMiB <= math.MaxUint64>>20) &&
		(a.PoolMiB == nil || *a.PoolMiB <= math.MaxUint64>>20)
}

// Compare the complete set of simple virtual disks. Do not estimate from
// used bytes on the source. The guest may write to any part of a disk.
func (g Guest) diskMiB() uint64 {
	if g.diskUnknown || g.changed || len(g.Disks) == 0 || len(g.Disks) > maxDisks {
		return 0
	}
	seen := map[string]bool{}
	var sum uint64
	for _, disk := range g.Disks {
		if !diskName.MatchString(disk.Target) || seen[disk.Target] || disk.Capacity == 0 ||
			disk.Capacity > 1<<53-1 || disk.Format != "raw" && disk.Format != "qcow2" {
			return 0
		}
		seen[disk.Target] = true
		sum += (disk.Capacity-1)>>20 + 1 // At most 16 disks, each smaller than 8 PiB.
	}
	return sum
}

// CapacityChecks provides a snapshot for a local copy. These figures
// never authorize staging, a boot or a live migration.
func CapacityChecks(g Guest, a Available) []Observation {
	memory := Observation{"Destination memory", "unknown", "Check available memory on the destination. No estimate was reported."}
	pool := Observation{"Full local disk copy", "unknown", "Check the selected MOS NodeControl pool on the destination. No available space was reported."}
	if !a.Valid() {
		return []Observation{memory, pool}
	}
	switch {
	case g.changed || g.Mode != "live" && g.Mode != "offline" || g.MemoryMiB == 0 || g.MemoryMiB > math.MaxUint64>>20:
		memory.Detail = "Verify guest state and the configured memory before comparing capacity."
	case a.MemoryMiB != nil:
		free := *a.MemoryMiB
		memory.Detail = fmt.Sprintf("Guest memory is %d MiB. The destination estimates %d MiB available. ", g.MemoryMiB, free)
		switch {
		case free >= g.MemoryMiB:
			memory.Status = "observed"
			memory.Detail += "Allow extra memory for the hypervisor and other workloads."
		case g.Mode == "offline":
			memory.Status = "unverified"
			memory.Detail += fmt.Sprintf("The guest must stay stopped. Check a shortfall of %d MiB before the next boot.", g.MemoryMiB-free)
		default:
			memory.Status = "blocked"
			memory.Detail += fmt.Sprintf("The live guest needs at least %d MiB more. Leave it running on the source.", g.MemoryMiB-free)
		}
	}
	need := g.diskMiB()
	switch {
	case need == 0:
		pool.Detail = "Verify all virtual disks and their capacities. A partial disk total could understate the space needed."
	case a.PoolMiB != nil:
		free := *a.PoolMiB
		pool.Detail = fmt.Sprintf("Virtual disks total %d MiB rounded up per disk. The selected MOS NodeControl pool has %d MiB available. ", need, free)
		if free < need {
			pool.Status = "blocked"
			pool.Detail += fmt.Sprintf("A full local copy needs at least %d MiB more on this pool. Review the storage mapping.", need-free)
		} else {
			pool.Status = "observed"
			pool.Detail += "Check the actual VM storage mapping and allow extra space for metadata and other files."
		}
	}
	return []Observation{memory, pool}
}
