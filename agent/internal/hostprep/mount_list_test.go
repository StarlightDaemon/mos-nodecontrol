package hostprep

import (
	"encoding/json"
	"strings"
	"testing"
)

const poolRecord = "2 1 253:33 / /mnt/guest-data rw - ext4 volume rw\n"
const otherRecord = "3 1 253:33 /app/private /srv/other rw - ext4 volume rw\n"

func TestPoolMountLists(t *testing.T) {
	for _, shape := range []string{"[]", "[null]"} {
		t.Run(shape, func(t *testing.T) {
			x := registeredStorage(t, true)
			x.disks = strings.ReplaceAll(x.disks, "[null]", shape)
			d := x.observe(t)
			if !d.Unmounted || d.poolMounts != 0 || d.atPool || !d.registered(*x.req.Pool) || x.mounts != 0 {
				t.Fatal("missing confirmed empty list")
			}
			x.disks = strings.Replace(x.disks, shape, `["/mnt/guest-data"]`, 1)
			x.mountTable(t, poolRecord)
			d = x.observe(t)
			v, proof, err := Evaluate(x.req, Facts{Disk: d})
			if err != nil || proof != "" || !v.NoChange || v.Blocked != "" || !d.atPool || d.Unmounted || d.poolMounts != 1 || d.Mounted == nil || x.mounts != 1 {
				t.Fatal("existing sole mount was not confirmed")
			}
		})
	}
}

func TestPoolInUseRemainsBlocked(t *testing.T) {
	for _, kind := range []string{"aliases", "missing identity", "both", "missing registration", "creation", "insufficient evidence"} {
		t.Run(kind, func(t *testing.T) {
			x := registeredStorage(t, true)
			x.mounted(t, true)
			x.disks = strings.Replace(x.disks, "[null]", "[]", 1)
			aliases := kind == "aliases" || kind == "both"
			noID := kind == "missing identity" || kind == "both"
			if aliases {
				x.disks = strings.Replace(x.disks, `["/mnt/guest-data"]`, `["/srv/other","/mnt/guest-data"]`, 1)
				x.mountTable(t, poolRecord+otherRecord)
			}
			if noID {
				x.disks = strings.Replace(x.disks, `"0x5000000000000001"`, "null", 1)
			}
			if kind == "missing registration" {
				x.index = "[]"
			}
			if kind == "creation" {
				x.req.Operation = Create
			}
			if kind == "insufficient evidence" {
				x.mount = func(string, string, string) (uint64, error) { return 0, ErrSurvey }
			}
			d := x.observe(t)
			if d.Unmounted || d.Mounted != nil || x.mounts != 0 {
				t.Fatal("non-exclusive mount measured")
			}
			_, f := fixture(x.req.Operation)
			d.Local, d.UnusedByHost, d.PathFree = true, true, true
			f.Disk = d
			v, p, err := Evaluate(x.req, f)
			if err != nil || p != "" || v.NoChange || v.Blocked == "" || !strings.Contains(v.After, "unchanged") || !strings.Contains(v.Before, "already") {
				t.Fatal("in-use disk actionable")
			}
			if aliases != strings.Contains(v.Before, "2 mount points") || aliases != strings.Contains(v.Blocked, "additional mounts") || noID != strings.Contains(v.Blocked, "worldwide") {
				t.Fatal("cause missing", v.Before, v.Blocked)
			}
			if (aliases || noID) && MountTarget(x.req, d) != "" {
				t.Fatal("unverified disk usable for receipt")
			}
			raw, _ := json.Marshal(v)
			for _, value := range []string{x.volume, x.table, x.part, "/srv/other", "/app/private", "253:33", "private-label"} {
				if strings.Contains(string(raw), value) {
					t.Fatal("private disk data in explanation")
				}
			}
		})
	}
}

func TestPoolMountListsNeedIndependentAgreement(t *testing.T) {
	for _, kind := range []string{"missing", "null", "mixed", "hidden parent", "hidden leaf", "reported only", "wrong target", "duplicate", "wrong root", "shadowed", "moved during check", "device without table"} {
		t.Run(kind, func(t *testing.T) {
			x := registeredStorage(t, true)
			x.disks = strings.ReplaceAll(x.disks, "[null]", "[]")
			switch kind {
			case "missing":
				x.disks = strings.Replace(x.disks, `"mountpoints":[]`, `"missing":[]`, 1)
			case "null":
				x.disks = strings.Replace(x.disks, "[]", "null", 1)
			case "mixed":
				x.disks = strings.Replace(x.disks, "[]", `[null,"/mnt/guest-data"]`, 1)
				x.mountTable(t, poolRecord)
			case "hidden parent":
				x.mountTable(t, "2 1 253:32 / /other rw - ext4 volume rw\n")
			case "hidden leaf":
				x.mountTable(t, poolRecord)
			case "device without table":
				x.mountInfo = ""
			default:
				x.disks = strings.Replace(x.disks, "[]", `["/mnt/guest-data"]`, 1)
				switch kind {
				case "reported only":
				case "wrong target":
					x.mountTable(t, otherRecord)
				case "duplicate":
					x.mountTable(t, poolRecord+otherRecord)
					x.disks = strings.Replace(x.disks, `["/mnt/guest-data"]`, `["/mnt/guest-data","/mnt/guest-data"]`, 1)
				case "wrong root":
					x.mountTable(t, strings.Replace(poolRecord, " / /mnt/", " /private /mnt/", 1))
				case "shadowed":
					x.mountTable(t, poolRecord+"4 1 8:1 / /mnt/guest-data ro - ext4 other ro\n")
				case "moved during check":
					x.mountTable(t, poolRecord)
					x.mount = func(string, string, string) (uint64, error) {
						x.mountTable(t, poolRecord+otherRecord)
						return 2048, nil
					}
				}
			}
			f, err := x.Observe(t.Context(), x.req)
			if kind == "wrong root" {
				if err != nil || f.Disk == nil || f.Disk.atPool || f.Disk.poolMounts != 0 || f.Disk.Unmounted {
					t.Fatal("subtree accepted as pool")
				}
				v, p, e := Evaluate(x.req, f)
				if e != nil || p != "" || v.Blocked == "" || v.NoChange {
					t.Fatal("subtree eligible")
				}
			} else if err != ErrSurvey || f.Disk != nil {
				t.Fatal("unconfirmed mount list accepted", err)
			}
			if x.mounts != 0 {
				t.Fatal("unexpected free space check")
			}
		})
	}
}
