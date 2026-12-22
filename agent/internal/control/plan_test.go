package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestLXCTies(t *testing.T) {
	f := lxcTies([]byte(strings.Join([]string{
		"# comment",
		"lxc.net.0.link = br0",
		"lxc.net.0.hwaddr = 02:00:00:00:00:07",
		"lxc.cgroup2.memory.max = 512M",
		"lxc.mount.entry = 10.0.0.5:/share srv nfs4 rw 0 0",
		"lxc.mount.entry = /srv/media media none bind 0 0",
		"lxc.cgroup2.devices.allow = c 226:* rwm",
		"lxc.net.1.type = veth",
		"lxc.net.0.ipv4.address = 10.0.0.20/24",
		"lxc.apparmor.profile = unconfined",
		"broken line",
	}, "\n")))
	if f.network != "br0" || f.address != "02:00:00:00:00:07" || f.memory != 512<<20 {
		t.Fatalf("facts: %+v", f)
	}
	classes := map[string]int{}
	for _, tie := range f.ties {
		classes[tie.Class]++
		if !tie.Refused || tie.Fix == "" {
			t.Fatalf("tie %+v", tie)
		}
	}
	if classes["networked"] != 1 || classes["local"] != 4 || classes["setting"] != 2 {
		t.Fatalf("classes %v in %+v", classes, f.ties)
	}
	if !strings.Contains(f.ties[0].What, "NFS4 mount from 10.0.0.5:/share") {
		t.Fatalf("networked tie: %+v", f.ties[0])
	}
	plain := lxcTies([]byte("lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.rootfs.path = dir:/x/rootfs\n"))
	if len(plain.ties) != 0 || plain.memory != 0 {
		t.Fatalf("portable container has ties: %+v", plain)
	}
	if none := lxcTies([]byte("lxc.net.0.link = br0\n")); len(none.ties) != 1 || !strings.Contains(none.ties[0].What, "fixed MAC") {
		t.Fatalf("missing MAC: %+v", none.ties)
	}
	for v, want := range map[string]uint64{"1073741824": 1 << 30, "2G": 2 << 30, "64k": 64 << 10, "max": 0, "": 0, "-1": 0} {
		if got, _ := parseBytes(v); got != want {
			t.Fatalf("parseBytes(%q) = %d", v, got)
		}
	}
}

func TestComposeTie(t *testing.T) {
	for reason, action := range map[string]string{
		"another container shares workload data":       "running and stopped containers",
		"nested or independently mounted data refused": "above and inside",
		"a pinned image could not be verified locally": "exact image digest",
	} {
		tie := composeTie("Compose mapping: " + reason + " private-marker")
		if !tie.Refused || !strings.Contains(tie.Fix, action) || strings.Contains(tie.What+tie.Fix, "private-marker") {
			t.Fatalf("unsafe or incomplete guidance for %q", reason)
		}
	}
	for reason, class := range map[string]string{
		"Compose mapping: unmanaged or anonymous volume":                                       "networked",
		"Compose mapping: select a dedicated data root containing only the mapped directories": "setting",
		"Compose mapping: unsupported port mapping":                                            "local",
		"Compose mapping: unexpected keys: network_mode":                                       "local",
		"Compose mapping: something new":                                                       "setting",
	} {
		if tie := composeTie(reason); tie.Class != class || !tie.Refused {
			t.Fatalf("%q: %+v", reason, tie)
		}
	}
}

func TestMemoryForNeverGuesses(t *testing.T) {
	dir := testutil.TempDir(t)
	s := &Service{plan: &planHooks{cgroup: dir}}
	ctx := context.Background()
	if m, from, q := s.memoryFor(ctx, "lxc", "guest", 300<<20); m == nil || *m != 300 || from != "limit" || q != "" {
		t.Fatalf("configured limit: %v %q %q", m, from, q)
	}
	if m, _, q := s.memoryFor(ctx, "lxc", "guest", 0); m != nil || q == "" {
		t.Fatalf("unreadable memory must be asked: %v %q", m, q)
	}
	cg := filepath.Join(dir, "lxc.payload.guest")
	must(t, os.Mkdir(cg, 0700))
	testutil.WriteFile(t, filepath.Join(cg, "memory.max"), "max\n")
	testutil.WriteFile(t, filepath.Join(cg, "memory.current"), "104857600\n")
	if m, from, _ := s.memoryFor(ctx, "lxc", "guest", 0); m == nil || *m != 100+64 || from != "measured" {
		t.Fatalf("measured: %v %q", m, from)
	}
	testutil.WriteFile(t, filepath.Join(cg, "memory.current"), "1073741824\n")
	if m, _, _ := s.memoryFor(ctx, "lxc", "guest", 0); m == nil || *m != 1024+256 {
		t.Fatalf("measured margin: %v", m)
	}
	testutil.WriteFile(t, filepath.Join(cg, "memory.max"), "268435456\n")
	if m, from, _ := s.memoryFor(ctx, "lxc", "guest", 0); m == nil || *m != 256 || from != "limit" {
		t.Fatalf("cgroup limit: %v %q", m, from)
	}
	id := strings.Repeat("a", 64)
	s.plan.native = func(_ context.Context, args ...string) (string, error) { return id + "\n", nil }
	if m, _, q := s.memoryFor(ctx, "compose", "app", 0); m != nil || q == "" {
		t.Fatalf("Compose without cgroup must be asked: %v", m)
	}
	cg = filepath.Join(dir, "system.slice", "docker-"+id+".scope")
	must(t, os.MkdirAll(cg, 0700))
	testutil.WriteFile(t, filepath.Join(cg, "memory.max"), "max\n")
	testutil.WriteFile(t, filepath.Join(cg, "memory.current"), "1048576\n")
	if m, from, _ := s.memoryFor(ctx, "compose", "app", 0); m == nil || *m != 1+64 || from != "measured" {
		t.Fatalf("Compose measured: %v %q", m, from)
	}
	s.plan.native = func(_ context.Context, args ...string) (string, error) { return "../escape", nil }
	if m, _, _ := s.memoryFor(ctx, "compose", "app", 0); m != nil {
		t.Fatal("unexpected container ID accepted")
	}
}

func TestListening(t *testing.T) {
	dir := testutil.TempDir(t)
	must(t, os.Mkdir(filepath.Join(dir, "net"), 0700))
	testutil.WriteFile(t, filepath.Join(dir, "net", "tcp"), "  sl  local_address rem_address   st\n   0: 00000000:1F90 00000000:0000 0A\n   1: 0100007F:0035 0100007F:9C40 01\n")
	testutil.WriteFile(t, filepath.Join(dir, "net", "udp6"), "  sl  local_address rem_address   st\n   0: 00000000000000000000000000000000:0035 00000000000000000000000000000000:0000 07\n")
	if got := strings.Join(listening(dir), ","); got != "tcp/8080,udp/53" {
		t.Fatalf("ports %q", got)
	}
}

func TestValidPlan(t *testing.T) {
	node, dest := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	ok := Command{Node: node, Operation: "plan", Kind: "lxc", Name: "guest", Destination: dest}
	if !validPlan(ok) {
		t.Fatal("valid plan refused")
	}
	for _, bad := range []Command{
		{Node: node, Operation: "plan", Kind: "docker", Name: "guest", Destination: dest},
		{Node: node, Operation: "plan", Kind: "lxc", Name: "../guest", Destination: dest},
		{Node: node, Operation: "plan", Kind: "lxc", Name: "guest", Destination: node},
		{Node: node, Operation: "plan", Kind: "lxc", Name: "guest", Destination: dest, TargetName: "other"},
		{Node: node, Operation: "auto-move", Kind: "lxc", Name: "guest", Destination: dest, Memory: 1, Archive: 1},
		{Node: node, Operation: "auto-move", Kind: "lxc", Name: "guest", Destination: dest, Memory: 1, Archive: 1, Expanded: 1 << 31},
	} {
		if validPlan(bad) {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if !validPlan(Command{Node: node, Operation: "auto-move", Kind: "compose", Name: "app", Destination: dest, Memory: 1, Archive: 1, Expanded: 1}) {
		t.Fatal("valid automatic move refused")
	}
	if !signedOnly["plan-facts"] {
		t.Fatal("plan-facts must be signed")
	}
}

// planHost gives one test server a fake LXC folder, /proc and network list.
func planHost(t *testing.T, n testPeer, mem string, ifaces map[string]string, configs map[string]string, names []string) {
	dir := testutil.TempDir(t)
	lxc, proc, netdir := filepath.Join(n.s.Config.PoolMountPath(), "plan-"+filepath.Base(dir), "lxc"), filepath.Join(dir, "proc"), filepath.Join(dir, "net")
	for _, d := range []string{lxc, filepath.Join(proc, "net"), netdir} {
		must(t, os.MkdirAll(d, 0700))
	}
	for name, config := range configs {
		must(t, os.MkdirAll(filepath.Join(lxc, name, "rootfs"), 0700))
		testutil.WriteFile(t, filepath.Join(lxc, name, "config"), config)
	}
	for name, address := range ifaces {
		must(t, os.Mkdir(filepath.Join(netdir, name), 0700))
		testutil.WriteFile(t, filepath.Join(netdir, name, "address"), address+"\n")
	}
	testutil.WriteFile(t, filepath.Join(proc, "meminfo"), "MemTotal: 8000000 kB\nMemAvailable: "+mem+" kB\n")
	testutil.WriteFile(t, filepath.Join(proc, "cpuinfo"), "processor : 0\nflags : fpu sse2\n")
	testutil.WriteFile(t, filepath.Join(proc, "net", "tcp"), "header\n")
	items := []inventory.Workload{}
	for _, name := range names {
		items = append(items, inventory.Workload{Kind: "lxc", Name: name, State: "running"})
	}
	n.s.plan = &planHooks{cgroup: filepath.Join(dir, "cgroup"), proc: proc, net: netdir, space: 10 << 30,
		native: func(_ context.Context, args ...string) (string, error) {
			switch args[0] {
			case "lxc-config":
				return lxc, nil
			case "du":
				return "209715200\t" + args[len(args)-1] + "\n209715200\ttotal", nil
			}
			return "", errors.New("unexpected command " + args[0])
		},
		inventory: func(context.Context) inventory.Snapshot { return inventory.Snapshot{Status: "ok", Items: items} },
	}
}

func checkFailed(p MovePlan, what string) bool {
	for _, c := range p.Checks {
		if strings.HasPrefix(c.What, what) {
			return !c.OK
		}
	}
	return false
}

func TestPlanAsksDestinationAndChangesNothing(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	guest := "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 256M\nlxc.rootfs.path = dir:/x/rootfs\n"
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": guest}, []string{"guest"})
	planHost(t, b, "4000000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:b1"}, map[string]string{}, nil)
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	// The first signed request records the signer (D-041); after that a plan writes nothing.
	_, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	before := listTree(t, b.s.Config.StateDir) + listTree(t, b.s.Config.PoolMountPath())
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	if !p.Ready || p.Blocked != "" || len(p.Ties) != 0 {
		t.Fatalf("plan not ready: %+v", p)
	}
	if *p.MemoryMiB != 256 || p.MemoryFrom != "limit" || *p.SizeMiB != 200 || *p.ArchiveMiB != 264 || *p.ExpandedMiB != 264 {
		t.Fatalf("sizes: mem %d from %s size %d archive %d", *p.MemoryMiB, p.MemoryFrom, *p.SizeMiB, *p.ArchiveMiB)
	}
	if p.DestinationPool != "pool" || len(p.Checks) != 9 {
		t.Fatalf("checks: %+v", p.Checks)
	}
	if after := listTree(t, b.s.Config.StateDir) + listTree(t, b.s.Config.PoolMountPath()); after != before {
		t.Fatalf("plan changed the destination's state:\n%s\n%s", before, after)
	}
	// The destination answers with outcomes only; its interfaces and addresses stay there.
	answer, err := b.s.planFacts(context.Background(), a.id.NodeID, planAsk{Kind: "lxc", Name: "guest", Guest: migration.Guest{Kind: "lxc", Name: "guest"}})
	must(t, err)
	if raw, _ := json.Marshal(answer); strings.Contains(string(raw), "br0") || strings.Contains(string(raw), "02:00:00:00:00:b1") {
		t.Fatalf("native details sent to the source: %s", raw)
	}
	if _, err := b.s.planFacts(context.Background(), a.id.NodeID, planAsk{Kind: "lxc", Name: "guest", Guest: migration.Guest{Kind: "compose", Name: "guest"}}); err == nil {
		t.Fatal("a guest of another kind was accepted")
	}
	if _, err := b.s.planFacts(context.Background(), a.id.NodeID, planAsk{Kind: "lxc", Name: "guest", Guest: migration.Guest{Kind: "lxc", Name: "guest"}, Ports: []string{"tcp/80; x"}}); err == nil {
		t.Fatal("a malformed port was accepted")
	}
	b2, _ := json.Marshal(p)
	if strings.Contains(string(b2), "portsWanted") {
		t.Fatal("internal field leaked")
	}

	// The destination already has a container of that name and that MAC, too little memory,
	// and no br0: each check says so, and the plan is not ready.
	planHost(t, b, "1000", map[string]string{"eth0": "02:00:00:00:00:b1"}, map[string]string{"other": "lxc.net.0.hwaddr = 02:00:00:00:00:07\n"}, []string{"guest"})
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	for _, what := range []string{"Enough free memory", "The name is free", "The network bridge", "The container's fixed MAC"} {
		if !checkFailed(p, what) {
			t.Fatalf("%s not refused: %+v", what, p.Checks)
		}
	}
	if p.Ready || checkFailed(p, "Same processor") {
		t.Fatalf("plan: %+v", p)
	}

	// Maintenance on the destination refuses there, as the move would.
	planHost(t, b, "4000000", map[string]string{"br0": "02:00:00:00:00:b1"}, map[string]string{}, nil)
	must(t, b.s.setMaintenance(true))
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || !checkFailed(p, "The destination accepts") {
		t.Fatalf("maintenance: %+v", p.Checks)
	}
	must(t, b.s.setMaintenance(false))

	// A source container with a networked mount is shown and refused.
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": guest + "lxc.mount.entry = 10.0.0.5:/media media nfs rw 0 0\n"}, []string{"guest"})
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || len(p.Ties) != 1 || p.Ties[0].Class != "networked" {
		t.Fatalf("networked tie: %+v", p.Ties)
	}

	// With workload controls locked on the destination, the plan is blocked with its answer.
	b.s.Write.Forget()
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || !strings.Contains(p.Blocked, "the destination could not be asked: peer refused: workload controls are locked on "+b.id.NodeID+" (open the MOS NodeControl page of that server") {
		t.Fatalf("locked destination: %+v", p)
	}
}

func listTree(t *testing.T, root string) string {
	var out []string
	must(t, filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		out = append(out, path+" "+info.ModTime().String())
		return nil
	}))
	return strings.Join(out, "\n")
}

func TestPlanOldDestination(t *testing.T) {
	a := newPeer(t, 1)
	olderServer(a, 404, "404 page not found") // a stand-in transport, no port
	dest := "22222222-2222-4222-8222-222222222222"
	if err := a.s.rpc(context.Background(), dest, "plan-facts", planAsk{}, &planFacts{}); !errors.Is(err, errOldPlanner) {
		t.Fatalf("old destination: %v", err)
	}
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\n"}, nil)
	p, err := a.s.makePlan(context.Background(), Command{Kind: "lxc", Name: "guest", Destination: dest})
	must(t, err)
	if p.Ready || !p.OldDestination || !strings.Contains(p.Blocked, "advanced mode") {
		t.Fatalf("old destination plan: %+v", p)
	}
}

// Lab finding F-1: a destination that has the move profile from the
// preparation but has never taken part in a move has no ownership folder
// yet. It must answer with facts without creating the folder or a lock.
func TestPlanDestinationWithoutOwnershipFolder(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	guest := "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 256M\nlxc.rootfs.path = dir:/x/rootfs\n"
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": guest}, []string{"guest"})
	planHost(t, b, "4000000", map[string]string{"br0": "02:00:00:00:00:b1"}, map[string]string{}, nil)
	fixture(t, b, a, sourceWorkload(a.id.NodeID, "guest"))
	if _, err := os.Lstat(b.s.ledger().Dir); !os.IsNotExist(err) {
		t.Fatalf("the destination already has an ownership folder (%v)", err)
	}
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	if strings.Contains(p.Blocked, "could not be asked") || p.DestinationPool != "pool" || len(p.Checks) == 0 {
		t.Fatalf("plan blocked by a missing ownership folder: %+v", p)
	}
	if _, err := os.Lstat(b.s.ledger().Dir); !os.IsNotExist(err) {
		t.Fatalf("plan-facts changed the ownership directory: %v", err)
	}
	must(t, b.s.ensureLedgerDir())
	_, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if files, err := os.ReadDir(b.s.ledger().Dir); err != nil || len(files) != 0 {
		t.Fatalf("plan-facts created ownership files: %v %v", files, err)
	}
	// A lost record with an existing ledger position is different
	// from the first use of a clean server.
	workload := sourceWorkload(a.id.NodeID, "guest")
	must(t, b.s.ledger().Adopt(workload))
	must(t, os.Rename(filepath.Join(b.s.ledger().Dir, workload+".json"), filepath.Join(b.s.ledger().Dir, "missing")))
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || p.Blocked == "" {
		t.Fatal("lost ownership was treated as an empty ledger")
	}
}

// OL-062 stays: with the plugin's folder gone from the pool that holds this
// server's state, plan-facts refuses and creates nothing.
func TestPlanFactsRefusesWhenStateFolderMissing(t *testing.T) {
	cfg := config.Defaults()
	cfg.PoolsRoot = testutil.TempDir(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	cfg.StateDir = filepath.Join(pool, ".mos-nodecontrol")
	must(t, os.MkdirAll(cfg.StateDir, 0o700))
	s := &Service{Config: cfg, NodeID: func() string { return "node-a" }, Write: inventory.New("http://127.0.0.1/api/v1")}
	must(t, s.Write.Unlock("fixture"))
	mos.KeepPrivateFolder(pool)
	must(t, os.Rename(cfg.StateDir, filepath.Join(pool, "aside")))
	_, err := s.planFacts(context.Background(), "", planAsk{Kind: "lxc", Name: "guest", Guest: migration.Guest{Kind: "lxc", Name: "guest"}})
	if !errors.Is(err, mos.ErrPrivateFolderMissing) {
		t.Fatalf("got %v, want the OL-062 refusal", err)
	}
	if _, err := os.Lstat(cfg.StateDir); !os.IsNotExist(err) {
		t.Fatalf("plan-facts recreated the plugin's folder (%v)", err)
	}
}

func TestAutoMoveStopsAtFirstRefusal(t *testing.T) {
	a := newPeer(t, 1)
	dest := "22222222-2222-4222-8222-222222222222"
	q := Command{Node: a.id.NodeID, Operation: "auto-move", Kind: "lxc", Name: "guest", Destination: dest, Memory: 256, Archive: 300, Expanded: 300}
	run := func(prepare, check, move error) ([]string, []string, error) {
		var calls, events []string
		a.s.plan = &planHooks{steps: &moveSteps{
			prepare: func(_ context.Context, c Command, progress func(int, string) error) error {
				calls = append(calls, "prepare "+c.Operation)
				if c.Memory != 256 || c.Archive != 300 || c.Expanded != 300 || c.Destination != dest {
					t.Fatalf("prepare got %+v", c)
				}
				_ = progress(50, "half")
				return prepare
			},
			check: func(_ context.Context, c Command, txn string) (string, error) {
				calls = append(calls, "check "+c.Operation)
				if c.Workload != sourceWorkload(a.id.NodeID, "guest") || txn != "txn" {
					t.Fatalf("check got %+v %s", c, txn)
				}
				return "guest can move", check
			},
			move: func(_ context.Context, workload, d, txn string, progress func(int, string) error) error {
				calls = append(calls, "move")
				_ = progress(100, "done")
				return move
			},
		}}
		err := a.s.autoMove(context.Background(), q, "txn", func(pct int, msg string) error {
			if pct < 0 || pct > 99 {
				t.Fatalf("progress %d", pct)
			}
			events = append(events, msg)
			return nil
		})
		return calls, events, err
	}
	calls, events, err := run(nil, nil, nil)
	if err != nil || strings.Join(calls, ",") != "prepare prepare-lxc,check preview,move" {
		t.Fatalf("success: %v %v", calls, err)
	}
	if !strings.Contains(strings.Join(events, "|"), "Step 1 of 3: half") || !strings.Contains(strings.Join(events, "|"), "Step 3 of 3: done") {
		t.Fatalf("events %v", events)
	}
	calls, _, err = run(errors.New("no fixed MAC"), nil, nil)
	if len(calls) != 1 || err == nil || !strings.Contains(err.Error(), "preparation refused: no fixed MAC. Nothing was moved") {
		t.Fatalf("prepare refusal: %v %v", calls, err)
	}
	calls, _, err = run(nil, errors.New("placement refused: insufficient or unknown available memory"), nil)
	if len(calls) != 2 || err == nil || !strings.Contains(err.Error(), "The transfer did not start") {
		t.Fatalf("check refusal: %v %v", calls, err)
	}
	calls, _, err = run(nil, nil, errors.New("destination did not approve placement"))
	if len(calls) != 3 || err == nil || !strings.Contains(err.Error(), "Ownership could not be confirmed") {
		t.Fatalf("move refusal: %v %v", calls, err)
	}
	// A move that stops once the workload is fenced, or after ownership has
	// passed, says where the workload is and where Resume is pressed.
	workload := sourceWorkload(a.id.NodeID, "guest")
	must(t, os.MkdirAll(a.s.ledger().Dir, 0700))
	must(t, a.s.ledger().Adopt(workload))
	_, _, err = run(nil, nil, errors.New("placement failed"))
	if err == nil || !strings.Contains(err.Error(), "source still holds ownership") || strings.Contains(err.Error(), "still runs") {
		t.Fatalf("owner without runtime evidence: %v", err)
	}
	g := migration.Grant{Transaction: "33333333-3333-4333-8333-333333333333", Workload: workload, Source: a.id.NodeID, Destination: dest, Epoch: 2, Digest: strings.Repeat("0", 64)}
	if err = a.s.ledger().Fence(g, failingQuarantine{errors.New("lost connection")}); err == nil {
		t.Fatal("fixture unexpectedly stopped")
	}
	_, _, err = run(nil, nil, errors.New("quarantine not confirmed"))
	if err == nil || !strings.Contains(err.Error(), "may still be active") || strings.Contains(err.Error(), "runs nowhere") {
		t.Fatalf("unconfirmed stop: %v", err)
	}
	must(t, a.s.ledger().Fence(g, noRuntime{}))
	_, _, err = run(nil, nil, errors.New("the other server could not be reached"))
	if err == nil || !strings.Contains(err.Error(), "source confirmed the stop") || !strings.Contains(err.Error(), "Resume interrupted move") {
		t.Fatalf("stopped while fenced: %v", err)
	}
	if _, err := a.s.ledger().Relinquish(dest, g); err != nil {
		t.Fatal(err)
	}
	_, _, err = run(nil, nil, errors.New("the other server could not be reached"))
	if err == nil || !strings.Contains(err.Error(), "may already be running there") || !strings.Contains(err.Error(), "Resume interrupted move") {
		t.Fatalf("stopped after the hand-over: %v", err)
	}
}

func TestPlanCompose(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, nil, nil)
	planHost(t, b, "4000000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:b1"}, nil, nil)
	cg := a.s.plan.cgroup
	id := strings.Repeat("b", 64)
	must(t, os.MkdirAll(filepath.Join(cg, "docker", id), 0700))
	testutil.WriteFile(t, filepath.Join(cg, "docker", id, "memory.max"), "536870912\n")
	testutil.WriteFile(t, filepath.Join(cg, "docker", id, "memory.current"), "1048576\n")
	spec := json.RawMessage(`{"services":{"web":{"image":"x@sha256:1","ports":[{"target":80,"published":"8080"}],"volumes":[]}},"volumes":["data"]}`)
	var asked json.RawMessage
	a.s.plan.digest = func(context.Context, string) (string, bool, error) { return "digest", true, nil }
	a.s.plan.compose = func(_ context.Context, p composePlacement, side, data, digest string) (composeFiles, error) {
		if side != "source" || digest != "digest" || p.ID != composeID(a.id.NodeID, "app") {
			t.Fatalf("source mapping %+v %s %s", p, side, digest)
		}
		return composeFiles{Spec: spec}, nil
	}
	volume := filepath.Join(a.s.Config.PoolMountPath(), "docker", "volumes", "compose_app_data", "_data")
	must(t, os.MkdirAll(volume, 0700))
	native := a.s.plan.native
	a.s.plan.native = func(ctx context.Context, args ...string) (string, error) {
		switch strings.Join(args[:2], " ") {
		case "docker ps":
			return id, nil
		case "docker volume":
			return volume, nil
		}
		return native(ctx, args...)
	}
	destCompose := errors.New("Compose mapping: image x@sha256:1 is not on this server")
	b.s.plan.compose = func(_ context.Context, p composePlacement, side, _, _ string) (composeFiles, error) {
		asked = p.Spec
		return composeFiles{}, destCompose
	}
	// An IPv6 listener on the port: whether it collides is not certain, so the
	// plan names the port and stays a note (D-091; the certain case is in portstop_test.go).
	testutil.WriteFile(t, filepath.Join(b.s.plan.proc, "net", "tcp6"), "header\n   0: 00000000000000000000000000000000:1F90 00000000000000000000000000000000:0000 0A\n")
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: b.id.NodeID}
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	if string(asked) != string(spec) {
		t.Fatalf("destination was not asked with the source's mapping: %s", asked)
	}
	if *p.MemoryMiB != 512 || p.MemoryFrom != "limit" || *p.SizeMiB != 200 {
		t.Fatalf("sizes %+v", p)
	}
	if len(p.Ties) != 1 || p.Ties[0].Refused || !strings.Contains(p.Ties[0].What, "tcp/8080") {
		t.Fatalf("port warning: %+v", p.Ties)
	}
	if !checkFailed(p, "The images") || p.Ready {
		t.Fatalf("destination mapping refusal not shown: %+v", p.Checks)
	}
	if !strings.Contains(p.Checks[len(p.Checks)-1].Detail, "is not on this server") {
		t.Fatalf("detail: %+v", p.Checks[len(p.Checks)-1])
	}

	// Once this source has prepared the project there, the stopped copy is the
	// workload itself: its name is not a clash and the mapping is not re-run.
	prepared := Profile{ID: composeID(a.id.NodeID, "app"), Kind: "compose", Name: "app", Peers: []string{a.id.NodeID},
		Data: filepath.Join(b.s.Config.PoolMountPath(), "nodecontrol-apps", "x"), Definition: filepath.Join(b.s.Config.PoolMountPath(), "appdata", "compose_app", "compose.yaml"),
		Template: filepath.Join(b.s.Config.StateDir, "templates", "t.yaml"),
		Guest:    migration.Guest{Kind: "compose", Name: "app", Memory: 1 << 20, Archive: 1 << 20, Expanded: 1 << 20, Network: "lo"}}
	raw, _ := json.Marshal([]Profile{prepared})
	must(t, os.WriteFile(filepath.Join(b.s.Config.StateDir, "profiles.json"), raw, 0600))
	b.s.plan.inventory = func(context.Context) inventory.Snapshot {
		return inventory.Snapshot{Status: "ok", Items: []inventory.Workload{{Kind: "compose", Name: "app", State: "stopped"}}}
	}
	asked = nil
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if asked != nil || p.Blocked != "" || checkFailed(p, "The name is free") || checkFailed(p, "The images") {
		t.Fatalf("prepared copy counted as a clash: %+v", p.Checks)
	}

	// With a saved profile on the source, the plan uses its figures (D-083).
	mine := prepared
	mine.Peers = []string{b.id.NodeID}
	mine.Data, mine.Definition = filepath.Join(a.s.Config.PoolMountPath(), "nodecontrol-apps", "x"), filepath.Join(a.s.Config.PoolMountPath(), "appdata", "compose_app", "compose.yaml")
	mine.Template = filepath.Join(a.s.Config.StateDir, "templates", "t.yaml")
	mine.Guest = migration.Guest{Kind: "compose", Name: "app", Memory: 300 << 20, Archive: 700 << 20, Expanded: 900 << 20, Network: "lo"}
	raw, _ = json.Marshal([]Profile{mine})
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "profiles.json"), raw, 0600))
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if *p.MemoryMiB != 300 || *p.ArchiveMiB != 700 || *p.ExpandedMiB != 900 || p.Saved == nil || *p.Saved.MeasuredMemoryMiB != 512 {
		t.Fatalf("saved Compose figures: %+v %+v", p, p.Saved)
	}
	if len(p.Ties) != 2 || p.Ties[0].Refused || !strings.Contains(p.Ties[0].What, "512 MiB") {
		t.Fatalf("memory above the saved figure: %+v %q", p.Ties, p.Blocked)
	}
	must(t, os.Remove(filepath.Join(a.s.Config.StateDir, "profiles.json")))

	// A source mapping refusal becomes a tie, and the plan is not ready.
	a.s.plan.compose = func(context.Context, composePlacement, string, string, string) (composeFiles, error) {
		return composeFiles{}, errors.New("Compose mapping: unmanaged or anonymous volume")
	}
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || len(p.Ties) == 0 || p.Ties[0].Class != "networked" {
		t.Fatalf("source refusal: %+v", p.Ties)
	}
}

// A web link that is not http:// or https:// is left behind by preparation;
// the plan says so without refusing (candidate review C-02).
func TestPlanSaysAScriptWebLinkStaysBehind(t *testing.T) {
	base := "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\n"
	for link, behind := range map[string]bool{"http://[ADDRESS]:8096": false, "http://[IP]:8096/web/": false, "https://media.example/": false, "": false,
		"javascript:alert(1)": true, "data:text/html,x": true, "Media": true} {
		f := lxcTies([]byte("#container_webui=" + link + "\n#container_webui=http://later\n" + base))
		got := false
		for _, tie := range f.ties {
			if strings.Contains(tie.What, "web link") {
				got = true
				if tie.Refused {
					t.Fatalf("%q: the link refuses the move", link)
				}
			}
		}
		if got != behind || len(f.ties) != map[bool]int{true: 1, false: 0}[behind] {
			t.Fatalf("%q: ties %+v", link, f.ties)
		}
	}
}
