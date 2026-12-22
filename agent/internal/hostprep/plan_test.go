package hostprep

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func fixture(op Operation) (Request, Facts) {
	f := Facts{Node: uuid.NewString(), Boot: uuid.NewString(), Revision: strings.Repeat("a", 64), Complete: true, Idle: true, IndependentRecovery: true}
	r := Request{Operation: op}
	if op.IsBridge() {
		r.Network = &Network{Segment: "services", Port: "enp4s0", Bridge: "br47", VLAN: 47, MTU: 1500}
		if op == UntaggedBridge {
			r.Network.VLAN = 0
		}
		f.Link = &Link{Name: r.Network.Port, MAC: "02:00:00:00:00:34", Index: 5, MTU: 1600, Physical: true, Up: true, Carrier: true, Unassigned: true, NamesFree: true, UnusedByHost: true, SwitchVerified: true, RollbackBeforeRestart: true}
	} else {
		r.Pool = &Pool{Name: "guest-data", Disk: "vdc", RequiredMiB: 1024}
		f.Disk = &Disk{Name: "vdc", WWN: "0x5000000000000001", Bytes: 8 << 30, Whole: true, Fixed: true, Writable: true, Unmounted: true, NoChildren: true, NoHolders: true, Unique: true, Local: true, UnusedByHost: true, PathFree: true}
		if op == Create {
			f.Disk.Disposable = true
			f.Disk.NameFree = true
			f.Disk.BlankVerified = true
		} else {
			f.Disk.RegisteredPool = r.Pool.Name
			f.Disk.RegistrationMatches = true
			f.Disk.Registration = strings.Repeat("e", 64)
			f.Disk.Device = "253:32"
			f.Disk.Filesystem = "ext4"
			f.Disk.UUID = uuid.NewString()
		}
	}
	return r, f
}

func TestProposalNeedsOneExactOperation(t *testing.T) {
	a, _ := fixture(Bridge)
	b, _ := fixture(Mount)
	for _, bad := range []Request{
		{}, {Operation: Create}, {Operation: Bridge, Network: a.Network, Pool: b.Pool},
		{Operation: Bridge, Pool: b.Pool}, {Operation: Mount, Network: a.Network},
		{Operation: "other", Pool: b.Pool},
	} {
		if _, p, err := Evaluate(bad, Facts{}); err != ErrRequest || p != "" {
			t.Fatal(bad, p, err)
		}
	}
	for _, op := range []Operation{Bridge, UntaggedBridge, Mount, Create} {
		r, f := fixture(op)
		v, p, err := Evaluate(r, f)
		if err != nil || v.Blocked != "" || !validDigest(p) || v.Irreversible != (op == Create) || v.Identity == "" || v.Impact == "" || v.Recovery == "" {
			t.Fatal(v, p, err)
		}
		b, _ := json.Marshal(v)
		for _, secret := range []string{f.Boot, f.Node, f.Revision, p} {
			if strings.Contains(string(b), secret) {
				t.Fatal("internal proof or server detail escaped")
			}
		}
		for _, mutate := range []func(*Facts){
			func(x *Facts) { x.Boot = uuid.NewString() },
			func(x *Facts) { x.Node = uuid.NewString() },
			func(x *Facts) { x.Revision = strings.Repeat("c", 64) },
			func(x *Facts) { x.Idle = false },
			func(x *Facts) { x.Complete = false },
			func(x *Facts) { x.IndependentRecovery = false },
		} {
			x := f
			mutate(&x)
			if _, changed, _ := Evaluate(r, x); changed == p {
				t.Fatal("unchanged approval after drift", op)
			}
		}
	}
}

func TestBridgeNeedsIndependentRecoveryAndSparePort(t *testing.T) {
	for _, mutate := range []func(*Network){
		func(n *Network) { n.Segment = "../route" }, func(n *Network) { n.Bridge = "eth0" },
		func(n *Network) { n.Port = "123bad" }, func(n *Network) { n.Port = "lo" },
		func(n *Network) { n.Port = "verylongport002" }, func(n *Network) { n.Port = n.Bridge },
		func(n *Network) { n.VLAN = 0 }, func(n *Network) { n.VLAN = 4095 }, func(n *Network) { n.MTU = 575 }, func(n *Network) { n.MTU = 9001 },
	} {
		r, _ := fixture(Bridge)
		mutate(r.Network)
		if r.Valid() {
			t.Fatal(*r.Network)
		}
	}
	for _, mutate := range []func(*Link){
		func(l *Link) { l.Name = "eth2" }, func(l *Link) { l.Index = 0 }, func(l *Link) { l.MAC = "01:00:00:00:00:04" },
		func(l *Link) { l.MTU = 1200 }, func(l *Link) { l.Physical = false }, func(l *Link) { l.Up = false },
		func(l *Link) { l.Carrier = false }, func(l *Link) { l.NamesFree = false }, func(l *Link) { l.Unassigned = false },
		func(l *Link) { l.UnusedByHost = false }, func(l *Link) { l.SwitchVerified = false }, func(l *Link) { l.RollbackBeforeRestart = false },
	} {
		r, f := fixture(Bridge)
		mutate(f.Link)
		if v, p, err := Evaluate(r, f); err != nil || v.Blocked == "" || p != "" {
			t.Fatal(v, p, err)
		}
	}
}

func TestPoolOperationsAreDisjoint(t *testing.T) {
	for _, op := range []Operation{Mount, Create} {
		for _, mutate := range []func(*Pool){
			func(p *Pool) { p.Name = "../root" }, func(p *Pool) { p.Disk = "sdb1" }, func(p *Pool) { p.Disk = "/dev/vdc" },
			func(p *Pool) { p.Disk = "dm-0" }, func(p *Pool) { p.RequiredMiB = 0 }, func(p *Pool) { p.RequiredMiB = 1 << 60 },
		} {
			r, _ := fixture(op)
			mutate(r.Pool)
			if r.Valid() {
				t.Fatal(*r.Pool)
			}
		}
		for _, mutate := range []func(*Disk){
			func(d *Disk) { d.Name = "sda" }, func(d *Disk) { d.WWN = "" }, func(d *Disk) { d.WWN = "0x0000000000000000" },
			func(d *Disk) { d.Whole = false }, func(d *Disk) { d.Bytes = 1 << 20 }, func(d *Disk) { d.Writable = false },
			func(d *Disk) { d.Fixed = false }, func(d *Disk) { d.NoChildren = false }, func(d *Disk) { d.NoHolders = false },
			func(d *Disk) { d.Unmounted = false }, func(d *Disk) { d.Unique = false }, func(d *Disk) { d.Local = false },
			func(d *Disk) { d.UnusedByHost = false }, func(d *Disk) { d.PathFree = false },
			func(d *Disk) { d.RegisteredPool = "other" }, func(d *Disk) { d.Filesystem = "xfs" }, func(d *Disk) { d.UUID = "unknown" },
			func(d *Disk) { d.RegistrationMatches = !d.RegistrationMatches },
			func(d *Disk) { d.Disposable = false; d.UUID = "" }, func(d *Disk) { d.NameFree = false; d.RegisteredPool = "" },
			func(d *Disk) { d.BlankVerified = false; d.Filesystem = "" },
		} {
			r, f := fixture(op)
			mutate(f.Disk)
			if v, p, err := Evaluate(r, f); err != nil || v.Blocked == "" || p != "" {
				t.Fatal(v, p, err)
			}
		}
		r, f := fixture(op)
		if op == Mount {
			r.Operation = Create
		} else {
			r.Operation = Mount
		}
		if _, p, _ := Evaluate(r, f); p != "" {
			t.Fatal("mount became creation or creation became mount")
		}
	}
}
