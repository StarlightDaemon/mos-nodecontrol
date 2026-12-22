package hostprep

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func validDevice(device string) bool {
	a, b, ok := strings.Cut(device, ":")
	major, e1 := strconv.ParseUint(a, 10, 12)
	minor, e2 := strconv.ParseUint(b, 10, 20)
	return ok && e1 == nil && e2 == nil && major != 0 && strconv.FormatUint(major, 10) == a && strconv.FormatUint(minor, 10) == b
}

func (b *blockRow) identifiable(dir string) bool {
	return validDevice(b.Device) && b.Device == value(dir, "dev") && b.RO != nil && b.RM != nil && b.Mounts != nil && b.Bytes > 0
}

// lsblk can report either [] or [null] for a device with no mounts.
// Neither is sufficient until checked against the kernel mount table.
func (b *blockRow) unmounted() bool {
	return b.Mounts != nil && (len(b.Mounts) == 0 || len(b.Mounts) == 1 && b.Mounts[0] == nil)
}

func (b *blockRow) sameMounts(paths map[string]string) bool {
	if paths == nil || b.Mounts == nil {
		return false
	}
	if b.unmounted() {
		return len(paths) == 0
	}
	if len(b.Mounts) != len(paths) {
		return false
	}
	seen := make(map[string]bool)
	for _, p := range b.Mounts {
		if p == nil || paths[*p] == "" || seen[*p] {
			return false
		}
		seen[*p] = true
	}
	return true
}

// Require sysfs and the block tree to agree before qualifying a filesystem.
// Never infer an empty device from an absent JSON children array alone.
func kernelPartitions(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 4096 {
		return nil, ErrSurvey
	}
	var found []string
	for _, entry := range entries {
		if entry.IsDir() && !missing(filepath.Join(dir, entry.Name(), "partition")) {
			found = append(found, entry.Name())
		}
	}
	return found, nil
}

// Only the first and sole GPT partition, reached through its selected
// parent, may supply an existing filesystem. A mapper, additional child,
// unexpected parent signature or missing ID cannot prove this layout.
func (s Survey) attachPartition(d *Disk, parent, child *blockRow) bool {
	name := firstPartition(parent.Name)
	if child.Name != name || child.Kind != "part" || child.Parent != parent.Name || len(child.Children) != 0 ||
		parent.Filesystem != "" || parent.UUID != "" || !canonicalID(parent.TableID) || !canonicalID(child.PartID) ||
		child.Table != "" && child.Table != "gpt" || child.TableID != "" && child.TableID != parent.TableID ||
		child.WWN != "" && child.WWN != parent.WWN {
		return false
	}
	dir := filepath.Join(s.root(), "block", name)
	direct, err := os.Stat(dir)
	under, e := os.Stat(filepath.Join(s.root(), "block", parent.Name, name))
	if err != nil || e != nil || !os.SameFile(direct, under) || !child.identifiable(dir) || value(dir, "partition") != "1" {
		return false
	}
	holders, err := os.ReadDir(filepath.Join(dir, "holders"))
	if err != nil {
		return false
	}
	d.NoHolders = d.NoHolders && len(holders) == 0
	d.Writable = d.Writable && !*child.RO
	d.Fixed = d.Fixed && !*child.RM
	d.Unmounted = d.Unmounted && child.unmounted()
	d.Partition = &Partition{Name: name, Device: child.Device, ID: child.PartID, TableID: parent.TableID, Bytes: child.Bytes}
	d.Filesystem, d.UUID = child.Filesystem, child.UUID
	return d.validVolume()
}

// Look below every disk. A duplicate may belong to a partition on
// another disk or appear elsewhere in a multipath topology.
func uniqueBlockTree(rows []blockRow, disk, part *blockRow) bool {
	conflict := func(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
	for i := range rows {
		row := &rows[i]
		if row != disk && row != part {
			if row.Name == "" || row.Device == "" || row.Name == disk.Name || row.Device == disk.Device ||
				conflict(disk.WWN, row.WWN) || conflict(disk.UUID, row.UUID) || conflict(disk.TableID, row.TableID) {
				return false
			}
			if part != nil && (row.Name == part.Name || row.Device == part.Device || conflict(part.UUID, row.UUID) || conflict(part.PartID, row.PartID)) {
				return false
			}
		}
		if !uniqueBlockTree(row.Children, disk, part) {
			return false
		}
	}
	return true
}
