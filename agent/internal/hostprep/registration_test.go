package hostprep

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func TestPoolRegistrationSingleDiskForm(t *testing.T) {
	x := registeredStorage(t, true)
	original := x.index
	before := x.observe(t).Registration
	if before == "" {
		t.Fatal("baseline registration missing")
	}
	for _, kind := range []string{"false", "true", "null", "0", `"false"`, "{}", "[]", `false,"CREATE_KEYFILE":false`, `false,"other":true`} {
		t.Run(kind, func(t *testing.T) {
			x.index = strings.Replace(original, `"shared":false`, `"shared":false,"create_keyfile":`+kind, 1)
			d := x.observe(t)
			if kind == "false" {
				if !d.registered(*x.req.Pool) || d.Registration != before {
					t.Fatal("optional disabled setting altered identity")
				}
			} else if d.RegistrationMatches || d.Registration != "" || MountTarget(x.req, d) != "" {
				t.Fatal("unsupported key-file option accepted")
			}
		})
	}
	// Recognizing a registration must never approve a disk already in use.
	x.index = strings.Replace(original, `"shared":false`, `"shared":false,"create_keyfile":false`, 1)
	x.mounted(t, true)
	x.disks = strings.NewReplacer(`["/mnt/guest-data"]`, `["/srv/other","/mnt/guest-data"]`, `"0x5000000000000001"`, "null", `[null]`, `[]`).Replace(x.disks)
	x.mountTable(t, poolRecord+otherRecord)
	d := x.observe(t)
	v, p, err := Evaluate(x.req, Facts{Disk: d})
	if err != nil || !d.RegistrationMatches || d.Mounted != nil || v.NoChange || p != "" || MountTarget(x.req, d) != "" || !strings.Contains(v.Blocked, "additional mounts") || !strings.Contains(v.Blocked, "worldwide") {
		t.Fatal("recognizing the MOS registration weakened the mount check")
	}
}

func TestPoolRegistrationRefusesConflicts(t *testing.T) {
	x := registeredStorage(t, true)
	saved := x.index
	other := strings.NewReplacer("1700000000000", "1700000000001", "guest-data", "another").Replace(saved)
	with := func(row string) string { return strings.TrimSuffix(saved, "]") + "," + strings.TrimPrefix(row, "[") }
	for kind, bad := range map[string]string{
		"empty": "[]", "null": "null", "bad json": saved + " {}", "unbounded": saved + strings.Repeat(" ", maxOutput),
		"missing id":             strings.Replace(saved, "1700000000000", "", 1),
		"same pool twice":        with(saved),
		"duplicate device":       with(other),
		"parity use":             with(strings.NewReplacer("data_devices", "parity_devices", "parity_devices", "data_devices").Replace(other)),
		"case alias":             with(strings.NewReplacer("another", "GUEST-DATA", x.volume, uuid.NewString()).Replace(other)),
		"duplicate registration": with(strings.NewReplacer("1700000000001", "1700000000000", x.volume, uuid.NewString()).Replace(other)),
		"duplicate key":          strings.Replace(saved, `"id":`, `"Id":1,"id":`, 1),
		"wrong pool":             strings.Replace(saved, "guest-data", "other", 1),
		"different uuid":         strings.Replace(saved, x.volume, uuid.NewString(), 1),
		"wrong filesystem":       strings.Replace(saved, "ext4", "xfs", 1),
		"unsupported":            strings.Replace(saved, "single", "array", 1),
		"automount missing":      strings.Replace(saved, `"automount":false,`, "", 1),
		"encrypted":              strings.Replace(saved, `"encrypted":false`, `"encrypted":true`, 1),
		"no encryption state":    strings.Replace(saved, `"encrypted":false`, `"encrypted":null`, 1),
		"shared":                 strings.Replace(saved, `"shared":false`, `"shared":true`, 1),
		"other device semantics": strings.Replace(saved, `"usage_alert":`, `"mapping":"private-label","usage_alert":`, 1),
		"missing parity":         strings.Replace(saved, `"parity_devices":[]`, `"parity_devices":null`, 1),
		"wrong slot":             strings.Replace(saved, `"slot":1`, `"slot":2`, 1),
		"raid group":             strings.Replace(saved, `"group":null`, `"group":"first"`, 1),
		"device path":            strings.Replace(saved, `"slot":1`, `"slot":1,"device":"private-label"`, 1),
	} {
		t.Run(kind, func(t *testing.T) {
			if bad == saved {
				t.Fatal("fixture")
			}
			x.index = bad
			d := x.observe(t)
			if d.RegistrationMatches || d.Registration != "" || d.RegisteredPool != "" || MountTarget(x.req, d) != "" {
				t.Fatal("ambiguous registration accepted")
			}
		})
	}
	x.index = with(strings.Replace(other, x.volume, uuid.NewString(), 1))
	original := x.observe(t).Registration
	x.index = strings.Replace(x.index, "private-label", "other comment", 1)
	if original == "" || x.observe(t).Registration != original {
		t.Fatal("unrelated settings affected device identity")
	}
}

func TestPoolRegistrationReadsOnlyBoundedRegularFile(t *testing.T) {
	root := testutil.TempDir(t)
	p := filepath.Join(root, "index.json")
	owner := uint32(os.Geteuid())
	testutil.WriteFile(t, p, "[]")
	require(t, os.Chmod(p, 0600))
	if b, err := readRegistration(p, owner); err != nil || string(b) != "[]" {
		t.Fatal("could not read existing registry")
	}
	bad := func(path string, uid uint32) {
		t.Helper()
		if b, err := readRegistration(path, uid); err != ErrSurvey || b != nil {
			t.Fatal("unsafe registry")
		}
	}
	bad(p, owner+1)
	missing := filepath.Join(root, "absent")
	bad(missing, owner)
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatal("created a registry")
	}
	require(t, os.Chmod(p, 0660))
	bad(p, owner)
	require(t, os.Chmod(p, 0600))
	for _, kind := range []string{"file", "parent", "pipe", "directory", "long", "empty", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(root, kind)
			switch kind {
			case "file":
				require(t, os.Symlink(p, path))
			case "parent":
				require(t, os.Symlink(root, path))
				path = filepath.Join(path, "index.json")
			case "pipe":
				require(t, unix.Mkfifo(path, 0600))
			case "directory":
				require(t, os.Mkdir(path, 0700))
			case "long":
				require(t, os.WriteFile(path, make([]byte, maxOutput+1), 0600))
			case "empty":
				require(t, os.WriteFile(path, nil, 0600))
			case "hardlink":
				require(t, os.Link(p, path))
				bad(p, owner)
			}
			bad(path, owner)
		})
	}
}

func TestPoolPartitionMustAgreeWithKernel(t *testing.T) {
	for _, kind := range []string{"two disks", "nested duplicate", "nested alias", "GPT clone", "partition clone", "physical disk alias", "different parent", "name", "extra partition", "sysfs only", "tree only", "partition number", "device mismatch", "partition holders", "disk holders", "read only", "removable", "mounted parent", "bind elsewhere", "signature on parent", "bad table", "zero part", "larger than disk", "incomplete mounts", "missing child", "repeated key"} {
		t.Run(kind, func(t *testing.T) {
			x := registeredStorage(t, true)
			var tree struct {
				Rows []blockRow `json:"blockdevices"`
			}
			require(t, json.Unmarshal([]byte(x.disks), &tree))
			root := &tree.Rows[0]
			part := &root.Children[0]
			other := blockRow{Name: "vdd", Device: "254:0", Children: []blockRow{{Name: "vdd1", Device: "254:1"}}}
			extra := &other.Children[0]
			sub := filepath.Join(x.root, "vdc1")
			bad := "private-label"
			yes := true
			switch kind {
			case "two disks":
				tree.Rows = append(tree.Rows, *root)
			case "nested duplicate":
				extra.UUID = strings.ToUpper(part.UUID)
			case "nested alias":
				extra.Device = part.Device
			case "GPT clone":
				other.TableID = root.TableID
			case "partition clone":
				extra.PartID = part.PartID
			case "physical disk alias":
				other.WWN = root.WWN
			case "different parent":
				part.Parent = "sda"
			case "name":
				part.Name = "../other"
			case "extra partition":
				root.Children = append(root.Children, *part)
			case "sysfs only":
				testutil.WriteFile(t, filepath.Join(x.root, "vdc2", "partition"), "2")
			case "tree only":
				require(t, os.Rename(sub, filepath.Join(x.sys, "retained")))
			case "partition number":
				testutil.WriteFile(t, filepath.Join(sub, "partition"), "2")
			case "device mismatch":
				part.Device = root.Device
			case "partition holders":
				testutil.WriteFile(t, filepath.Join(sub, "holders", "mapper"), "")
			case "disk holders":
				testutil.WriteFile(t, filepath.Join(x.root, "holders", "active"), "")
			case "read only":
				part.RO = &yes
			case "removable":
				part.RM = &yes
			case "mounted parent":
				root.Mounts = []*string{&bad}
			case "bind elsewhere":
				part.Mounts = []*string{&bad}
			case "signature on parent":
				root.Filesystem = "ext4"
			case "bad table":
				root.Table = "dos"
			case "zero part":
				part.Bytes = 0
			case "larger than disk":
				part.Bytes = root.Bytes + 1
			case "incomplete mounts":
				part.Mounts = nil
			case "missing child":
				root.Children = nil
				root.Table, root.TableID = "", ""
			}
			tree.Rows = append(tree.Rows, other)
			raw, err := json.Marshal(tree)
			require(t, err)
			x.disks = string(raw)
			if kind == "repeated key" {
				x.disks = strings.Replace(x.disks, `"name":"vdc"`, `"name":"bad","name":"vdc"`, 1)
			}
			f, err := x.Observe(t.Context(), x.req)
			if err == ErrSurvey {
				return
			}
			require(t, err)
			if f.Disk == nil || f.Disk.Mounted != nil || x.mounts != 0 {
				t.Fatal("unverified mount")
			}
			_, full := fixture(Mount)
			d := f.Disk
			d.Local, d.PathFree, d.UnusedByHost = true, true, true
			full.Disk = d
			if v, p, _ := Evaluate(x.req, full); p != "" || v.Blocked == "" || strings.Contains(v.Before, bad) {
				t.Fatal("authorized ambiguous storage")
			}
		})
	}
}

func TestPoolCreationStillNeedsNoPartition(t *testing.T) {
	r, f := fixture(Create)
	x := registeredStorage(t, true)
	f.Disk.Partition = x.observe(t).Partition
	for _, claim := range []bool{true, false} {
		f.Disk.NoChildren = claim
		v, p, _ := Evaluate(r, f)
		if !v.Irreversible || p != "" || v.Blocked == "" {
			t.Fatal("offered to initialize a partitioned disk")
		}
	}
	if firstPartition("nvme0n1") != "nvme0n1p1" || firstPartition("sda") != "sda1" {
		t.Fatal("partition name")
	}
}
