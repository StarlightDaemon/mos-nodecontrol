package hostprep

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type storageFixture struct {
	*observations
	req                              Request
	root, volume, table, part, index string
	free                             uint64
	mounts                           int
}

func registeredStorage(t *testing.T, partition bool) *storageFixture {
	t.Helper()
	req, _ := fixture(Mount)
	x := &storageFixture{observations: newSurvey(t), req: req, volume: uuid.NewString(), table: uuid.NewString(), part: uuid.NewString(), free: 2048}
	x.root = filepath.Join(x.sys, "block", "vdc")
	x.index = `[{"id":"1700000000000","name":"guest-data","type":"single","automount":false,"comment":"private-label","index":1,"data_devices":[{"slot":1,"id":"` + x.volume + `","filesystem":"ext4","group":null,"durability":null}],"parity_devices":[],"config":{"encrypted":false,"shared":false,"usage_alert":{"warning":70}}}]`
	x.registry = func() ([]byte, error) { return []byte(x.index), nil }
	device := "253:32"
	if partition {
		device = "253:33"
		sub := filepath.Join(x.root, "vdc1")
		class := filepath.Join(x.sys, "block", "vdc1")
		require(t, os.Rename(class, sub))
		require(t, os.Symlink(sub, class))
		require(t, os.Mkdir(filepath.Join(sub, "holders"), 0700))
		testutil.WriteFile(t, filepath.Join(sub, "partition"), "1\n")
		testutil.WriteFile(t, filepath.Join(sub, "dev"), device+"\n")
		child := `{"name":"vdc1","pkname":"vdc","type":"part","maj:min":"253:33","size":4294967296,"ro":false,"rm":false,"fstype":"ext4","uuid":"` + x.volume + `","pttype":"gpt","ptuuid":"` + x.table + `","partuuid":"` + x.part + `","mountpoints":[null]}`
		x.disks = `{"blockdevices":[` + strings.Replace(diskRow, `"pttype":null`, `"pttype":"gpt","ptuuid":"`+x.table+`","children":[`+child+`]`, 1) + `]}`
	} else {
		x.disks = strings.Replace(x.disks, `"fstype":null,"uuid":null`, `"fstype":"ext4","uuid":"`+x.volume+`"`, 1)
	}
	x.mount = func(path, dev, volume string) (uint64, error) {
		x.mounts++
		if path != "/mnt/guest-data" || dev != device || volume != x.volume {
			t.Fatal("unchecked mount identity")
		}
		return x.free, nil
	}
	return x
}

func (x *storageFixture) mounted(t *testing.T, partition bool) {
	t.Helper()
	device := "253:32"
	if partition {
		device = "253:33"
	}
	x.mountTable(t, "2 1 "+device+" / /mnt/guest-data rw - ext4 volume rw\n")
	x.disks = strings.Replace(x.disks, `"mountpoints":[null]`, `"mountpoints":["/mnt/guest-data"]`, 1)
}

func (x *storageFixture) observe(t *testing.T) *Disk {
	t.Helper()
	f, err := x.Observe(t.Context(), x.req)
	require(t, err)
	if f.Complete || f.Disk == nil || f.Disk.Disposable || f.Disk.UnusedByHost {
		t.Fatal("authorized from kernel data")
	}
	v, p, err := Evaluate(x.req, f)
	if err != nil || p != "" || (v.Blocked == "") != v.NoChange {
		t.Fatal("unsafe standalone proposal")
	}
	raw, err := json.Marshal(v)
	require(t, err)
	for _, hidden := range []string{x.volume, x.table, x.part, "253:33", "253:32", "private-label", "/mnt/", x.sys, "1700000000000", f.Disk.Registration} {
		if hidden != "" && strings.Contains(string(raw), hidden) {
			t.Fatal("private registration detail escaped")
		}
	}
	return f.Disk
}

func TestRegisteredExt4Preview(t *testing.T) {
	for _, partition := range []bool{true, false} {
		x := registeredStorage(t, partition)
		d := x.observe(t)
		if !d.registered(*x.req.Pool) || !d.Unique || !d.Unmounted || d.Mounted != nil || x.mounts != 0 || partition != (d.Partition != nil) || d.NoChildren == partition {
			t.Fatal("missing device proof")
		}
		_, f := fixture(Mount)
		d.Local, d.PathFree, d.UnusedByHost = true, true, true
		f.Disk = d
		v, proof, err := Evaluate(x.req, f)
		if err != nil || proof == "" || v.Blocked != "" || !strings.Contains(v.Before, "matches the saved MOS pool") {
			t.Fatal("qualified mount blocked")
		}
		if partition {
			if !strings.Contains(v.Before, "4096 MiB") || !strings.Contains(v.Before, "8192 MiB") {
				t.Fatal("confused partition and disk")
			}
			x.req.Pool.RequiredMiB = 5000
			if v, p, _ := Evaluate(x.req, f); p != "" || !strings.Contains(v.Blocked, "smaller") {
				t.Fatal("raw disk capacity used for small filesystem")
			}
			x.req.Pool.RequiredMiB = 1024
		}
		expected := MountTarget(x.req, d)
		if !validDigest(expected) || Target(x.req, d.WWN) != "" {
			t.Fatal("incomplete durable binding")
		}
		x.mounted(t, partition)
		after := x.observe(t)
		if x.mounts != 1 || after.Mounted == nil || after.Mounted.target != expected || after.Mounted.FreeMiB() != x.free {
			t.Fatal("held mount was not matched")
		}
		v, p, _ := Evaluate(x.req, Facts{Disk: after})
		if p != "" || !v.NoChange || v.Blocked != "" || !strings.Contains(v.Before, "2048 MiB") || !strings.Contains(v.After, "unchanged") {
			t.Fatal("missing already-mounted guidance")
		}
		f.Disk = after
		h := &localTest{f: f}
		for _, stale := range []string{"", proof, expected} {
			if _, err := simulatedEngine(h).Submit(t.Context(), f.Node, "mos-admin/operator", x.req, stale, "", ""); err == nil || h.calls != 0 || h.r.ID != "" {
				t.Fatal("already mounted pool reached reservation or submission")
			}
		}
		for _, mutate := range []func(*Disk){
			func(d *Disk) { d.atPool = false },
			func(d *Disk) { d.Unmounted = true },
			func(d *Disk) { d.UUID = uuid.NewString() },
			func(d *Disk) { d.Unique = false },
		} {
			wrong := *after
			mutate(&wrong)
			if v, p, _ := Evaluate(x.req, Facts{Disk: &wrong}); v.NoChange || p != "" || v.Blocked == "" {
				t.Fatal("conflicting observations passed as mounted")
			}
		}
		x.req.Pool.RequiredMiB = 9000
		v, p, _ = Evaluate(x.req, Facts{Disk: x.observe(t)})
		if v.NoChange || p != "" || !strings.Contains(v.Blocked, "less free") {
			t.Fatal("lost actual space warning for undersized disk")
		}
		x.req.Pool.RequiredMiB = 1024
		x.free = 1
		v, p, _ = Evaluate(x.req, Facts{Disk: x.observe(t)})
		if v.NoChange || p != "" || !strings.Contains(v.Blocked, "less free") {
			t.Fatal("lost space warning")
		}
		x.free = 10000
		if x.observe(t).Mounted != nil {
			t.Fatal("impossible capacity")
		}
	}
}

func TestRegisteredPoolRequiresFreshStorage(t *testing.T) {
	for _, mutate := range []string{"filesystem", "hardware", "partition", "table", "size", "registration", "automount", "device"} {
		t.Run(mutate, func(t *testing.T) {
			x := registeredStorage(t, true)
			d := x.observe(t)
			_, f := fixture(Mount)
			d.Local, d.UnusedByHost, d.PathFree = true, true, true
			f.Disk = d
			h := &localTest{f: f}
			_, proof, _ := Evaluate(x.req, f)
			expected := MountTarget(x.req, d)
			h.afterReserve = func(f *Facts) {
				switch mutate {
				case "filesystem":
					d.UUID = uuid.NewString()
				case "hardware":
					d.WWN = "0x5000000000000002"
				case "partition":
					d.Partition.ID = uuid.NewString()
				case "table":
					d.Partition.TableID = uuid.NewString()
				case "size":
					d.Partition.Bytes--
				case "registration":
					x.index = strings.Replace(x.index, "1700000000000", "1700000000001", 1)
					d.matchPool(*x.req.Pool, []byte(x.index))
				case "automount":
					x.index = strings.Replace(x.index, `"automount":false`, `"automount":true`, 1)
					d.matchPool(*x.req.Pool, []byte(x.index))
				case "device":
					d.Partition.Device = "253:34"
				}
			}
			r, err := simulatedEngine(h).Submit(t.Context(), f.Node, "mos-admin/operator", x.req, proof, "", "")
			if err != ErrChanged || r.State != Cancelled || h.calls != 0 || r.Target != expected {
				t.Fatal("storage changed during reservation")
			}
			if (MountTarget(x.req, d) == expected) != (mutate == "device") {
				t.Fatal("stable target changed incorrectly")
			}
		})
	}
}

func TestRegisteredMountNeedsIndependentProof(t *testing.T) {
	x := registeredStorage(t, true)
	d := x.observe(t)
	d.Local, d.PathFree, d.UnusedByHost = true, true, true
	_, f := fixture(Mount)
	f.Disk = d
	_, proof, _ := Evaluate(x.req, f)
	before := MountTarget(x.req, d)
	h := &localTest{f: f, applyErr: errors.New("unknown reply")}
	eng := simulatedEngine(h)
	r, err := eng.Submit(t.Context(), f.Node, "mos-admin/operator", x.req, proof, "", "")
	if err != ErrUncertain || r.State != Inspect || h.calls != 1 || r.Target != before {
		t.Fatal("ambiguous effect was accepted")
	}
	x.mounted(t, true)
	measured := x.observe(t).Mounted
	if measured == nil {
		t.Fatal("missing measurement")
	}
	for _, broken := range []*MountedPool{nil, {target: strings.Repeat("f", 64), free: x.free}, {target: before, free: 1}} {
		h.alter = func(v *Result) { v.Pool, v.FreeMiB = broken, x.free }
		if _, err = eng.Reconcile(t.Context(), f.Node, r.ID); err != ErrUncertain || h.r.State != Inspect || h.calls != 1 {
			t.Fatal("reported success overrode missing or stale proof")
		}
	}
	h.alter = func(v *Result) { v.Pool, v.FreeMiB = measured, measured.FreeMiB() }
	if done, err := eng.Reconcile(t.Context(), f.Node, r.ID); err != nil || done.State != Applied || h.calls != 1 {
		t.Fatal("failed reconciliation, or repeated the mount")
	}
}

func TestRegisteredPoolRequiresStableSnapshots(t *testing.T) {
	for _, kind := range []string{"changed registry", "lost registry", "changed block tree", "lost mount", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			x := registeredStorage(t, true)
			x.mounted(t, true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			available := true
			x.registry = func() ([]byte, error) {
				if !available {
					return nil, errors.New("private-label")
				}
				return []byte(x.index), nil
			}
			x.mount = func(_, _, _ string) (uint64, error) {
				switch kind {
				case "changed registry":
					x.index += " "
				case "lost registry":
					available = false
				case "changed block tree":
					x.disks = strings.Replace(x.disks, x.part, uuid.NewString(), 1)
				case "lost mount":
					return 0, errors.New("private-label")
				case "cancelled":
					cancel()
				}
				return 2000, nil
			}
			f, err := x.Observe(ctx, x.req)
			if kind == "lost mount" {
				if err != nil || f.Disk.Mounted != nil || f.Disk.Unmounted {
					t.Fatal("lost mount accepted")
				}
			} else if err != ErrSurvey || f.Disk != nil {
				t.Fatal("retained stale storage")
			}
		})
	}
}

func TestMeasuredCapacity(t *testing.T) {
	record := "25 1 253:33 / /mnt/example rw - ext4 /dev/example rw"
	device := unix.Mkdev(253, 33)
	fs := unix.Statfs_t{Type: unix.EXT4_SUPER_MAGIC, Bsize: 4096, Blocks: 1 << 20, Bfree: 1 << 19, Bavail: 1 << 18}
	if n, e := measuredCapacity(record, "253:33", device, fs); e != nil || n != 1024 {
		t.Fatal("wrong usable capacity")
	}
	for _, bad := range []func(*unix.Statfs_t){
		func(f *unix.Statfs_t) { f.Bsize = 0 }, func(f *unix.Statfs_t) { f.Flags = unix.ST_RDONLY }, func(f *unix.Statfs_t) { f.Type = unix.TMPFS_MAGIC },
		func(f *unix.Statfs_t) { f.Bfree = 0 }, func(f *unix.Statfs_t) { f.Blocks = 1 }, func(f *unix.Statfs_t) { f.Blocks, f.Bavail, f.Bfree = math.MaxUint64, math.MaxUint64, math.MaxUint64 },
	} {
		v := fs
		bad(&v)
		if _, e := measuredCapacity(record, "253:33", device, v); e != ErrSurvey {
			t.Fatal("bad capacity")
		}
	}
	if _, e := measuredCapacity(record, "253:33", unix.Mkdev(253, 32), fs); e != ErrSurvey {
		t.Fatal("descriptor describes different mount")
	}
	if _, e := measuredCapacity(record, "253:34", unix.Mkdev(253, 34), fs); e != ErrSurvey {
		t.Fatal("mount table disagrees")
	}
}

func TestPoolAvailableRequiresHeldMount(t *testing.T) {
	dir := testutil.TempDir(t)
	mounts := filepath.Join(dir, "mountinfo")
	testutil.WriteFile(t, mounts, "1 0 253:32 / "+dir+" rw - ext4 sample rw\n")
	link := filepath.Join(dir, "link")
	require(t, os.Symlink(dir, link))
	for _, path := range []string{"", "/", dir, link, filepath.Join(dir, "missing")} {
		if free, err := PoolAvailableMiB(mounts, path); err != ErrSurvey || free != 0 {
			t.Fatal("counted ordinary or unverified storage")
		}
	}
	for _, identity := range [][2]string{{"", ""}, {"253:32", ""}, {"", uuid.NewString()}} {
		if _, err := mountedCapacity(dir, identity[0], identity[1]); err != ErrSurvey {
			t.Fatal("mount proof lost device binding")
		}
	}
}
