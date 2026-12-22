package vmcheck

import (
	"math"
	"strings"
	"testing"
)

func sampleCapacity() (Guest, Available) {
	m, d := uint64(1024), uint64(11)
	g := Guest{Mode: "live", MemoryMiB: 1024, Disks: []Disk{
		{Target: "vda", Format: "raw", Capacity: 9<<20 + 1},
		{Target: "sda", Format: "qcow2", Capacity: 512},
	}}
	return g, Available{MemoryMiB: &m, PoolMiB: &d}
}

func TestCapacityChecksFullAndPartial(t *testing.T) {
	g, a := sampleCapacity()
	rows := CapacityChecks(g, a)
	if len(rows) != 2 || rows[0].Status != "observed" || rows[1].Status != "observed" || !strings.Contains(rows[1].Detail, "11 MiB") {
		t.Fatal("disk rounding or exact capacity")
	}
	*a.MemoryMiB, *a.PoolMiB = 0, 9
	rows = CapacityChecks(g, a)
	if rows[0].Status != "blocked" || rows[1].Status != "blocked" || !strings.Contains(rows[0].Detail, "1024 MiB more") || !strings.Contains(rows[1].Detail, "2 MiB more") {
		t.Fatal("missing measured shortfalls")
	}
	g.Mode = "offline"
	rows = CapacityChecks(g, a)
	if rows[0].Status != "unverified" || !strings.Contains(rows[0].Detail, "next boot") || rows[1].Status != "blocked" {
		t.Fatal("offline memory treated as running")
	}
	a.MemoryMiB = nil
	rows = CapacityChecks(g, a)
	if rows[0].Status != "unknown" || rows[1].Status != "blocked" {
		t.Fatal("lost independent disk measurement")
	}
	g, a = sampleCapacity()
	a.PoolMiB = nil
	rows = CapacityChecks(g, a)
	if rows[0].Status != "observed" || rows[1].Status != "unknown" {
		t.Fatal("lost independent memory estimate")
	}
	rows = CapacityChecks(g, Available{})
	if rows[0].Status != "unknown" || rows[1].Status != "unknown" {
		t.Fatal("older peer counted as measured")
	}
}

func TestCapacityChecksIncompleteGuest(t *testing.T) {
	for _, alter := range []func(*Guest){
		func(g *Guest) { g.Disks[1].Capacity = 0 },
		func(g *Guest) { g.Disks[1].Capacity = 1 << 53 },
		func(g *Guest) { g.Disks[1].Target = g.Disks[0].Target },
		func(g *Guest) { g.Disks[1].Target = "unknown" },
		func(g *Guest) { g.Disks[1].Format = "unknown" },
		func(g *Guest) { g.Disks = nil },
		func(g *Guest) { g.diskUnknown = true },
		func(g *Guest) { g.changed = true },
	} {
		g, a := sampleCapacity()
		alter(&g)
		rows := CapacityChecks(g, a)
		if rows[1].Status != "unknown" || strings.Contains(rows[1].Detail, "11 MiB") || g.changed && rows[0].Status != "unknown" {
			t.Fatal("incomplete guest data used for comparison")
		}
	}
	for _, limit := range []uint64{math.MaxUint64, (math.MaxUint64 >> 20) + 1} {
		g, a := sampleCapacity()
		*a.PoolMiB = limit
		if a.Valid() || CapacityChecks(g, a)[1].Status != "unknown" {
			t.Fatal("overflowing pool")
		}
		_, a = sampleCapacity()
		*a.MemoryMiB = limit
		if a.Valid() || CapacityChecks(g, a)[0].Status != "unknown" {
			t.Fatal("overflowing memory")
		}
	}
}

func TestCapacityChecksOnlyCompleteStorage(t *testing.T) {
	for _, kind := range []string{"simple", "changed", "backing", "attached medium", "shared", "ambiguous size"} {
		t.Run(kind, func(t *testing.T) {
			p, data := simulated(t)
			base := "dumpxml " + testID
			xml := sampleXML
			switch kind {
			case "changed":
				data[base] = strings.Replace(xml, "2097152", "1048576", 1)
			case "backing":
				xml = strings.Replace(xml, "</disk>", `<backingStore type="file"><source file="/other"/></backingStore></disk>`, 1)
			case "attached medium":
				xml = strings.Replace(xml, `device="disk"`, `device="cdrom"`, 1)
			case "shared":
				xml = strings.Replace(xml, "</disk>", "<shareable/></disk>", 1)
			case "ambiguous size":
				data["domblkinfo "+testID+" vda"] = "Capacity: 512\nCapacity: 1000"
			}
			if kind != "changed" {
				data[base], data[base+" --inactive"] = xml, xml
			}
			g, err := p.Guest(t.Context(), "guest-a")
			if err != nil {
				t.Fatal(err)
			}
			free := uint64(10240)
			rows := CapacityChecks(g, Available{MemoryMiB: &free, PoolMiB: &free})
			if (rows[1].Status == "unknown") != (kind != "simple") || (rows[0].Status == "unknown") != (kind == "changed") {
				t.Fatal("trusted a partial or conflicted disk measurement")
			}
		})
	}
}
