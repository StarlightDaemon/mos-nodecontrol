package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// Moving a workload again (lab finding F-3, seen on MOS servers with 0.9.22):
// a workload that already has a saved move profile on its owner is moved
// again with Automatic. Three servers in one test, over the real signed
// transport; only the native helpers are replaced. Preparation's helper
// (provision.py) becomes a small script that keeps the container's portable
// settings in the server's state folder and, like the real one, refuses a
// template that differs from the one saved there. runtime.py becomes a
// stand-in that carries those settings with the move.

// fakeProvision mirrors what runtime/provision.py returns and the one
// refusal that matters here: an existing template must not change.
const fakeProvision = `import json, os, sys
q = json.load(sys.stdin)
pool, state, name, uid = q["pool"], q["state"], q["name"], q["id"]
if q["side"] == "source":
    with open(os.path.join(state, "fake-container.json")) as f:
        fields = json.load(f)
else:
    fields = q["fields"]
    with open(os.path.join(state, "fake-incoming.json"), "w") as f:
        json.dump(fields, f)
root = os.path.join(pool, "lxc", name, "rootfs")
text = "".join(k + " = " + fields[k] + "\n" for k in sorted(fields)) + "lxc.rootfs.path = dir:" + root + "\nlxc.uts.name = " + name + "\n"
template = os.path.join(state, "templates", uid + ".conf")
os.makedirs(os.path.dirname(template), exist_ok=True)
if os.path.exists(template):
    if open(template).read() != text:
        sys.exit("existing template differs; inspect the original preparation")
else:
    with open(template, "w") as f:
        f.write(text)
print(json.dumps({"definition": os.path.join(pool, "lxc", name, "config"), "data": root, "template": template, "fields": fields}))
`

var guestFields = map[string]string{"lxc.include": "/usr/share/lxc/config/common.conf", "lxc.net.0.type": "veth",
	"lxc.net.0.link": "br0", "lxc.net.0.hwaddr": "02:00:00:00:00:07"}

// againHosts gives three linked servers what a move needs; a owns guest.
func againHosts(t *testing.T) (a, b, c testPeer) {
	t.Helper()
	a, b, c = threePaired(t)
	routeAll(a, b, c)
	routeAll(b, a, c)
	routeAll(c, a, b)
	dir := testutil.TempDir(t)
	script := filepath.Join(dir, "provision.py")
	must(t, os.WriteFile(script, []byte(fakeProvision), 0o600))
	python := filepath.Join(dir, "python3")
	must(t, os.WriteFile(python, []byte("#!/bin/sh\nexec /usr/bin/python3 -B -I '"+script+"'\n"), 0o755))
	old := Python
	Python = python
	t.Cleanup(func() { Python = old })
	for _, n := range []testPeer{a, b, c} {
		n.s.native = againRuntime(n)
	}
	raw, _ := json.Marshal(guestFields)
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "fake-container.json"), raw, 0o600))
	owns(t, a, b, c)
	return a, b, c
}

// againRuntime stands in for runtime.py on one server. Quarantine takes the
// container's settings away; activation puts the received ones in place.
func againRuntime(n testPeer) func(runtimeAdapter, string, migration.Grant, any) error {
	state := n.s.Config.StateDir
	return func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "adopt", "source-check", "prepare":
		case "quarantine":
			return os.Rename(filepath.Join(state, "fake-container.json"), filepath.Join(state, "fake-retained.json"))
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0o600)
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: runtime.GOARCH, CPU: []string{}, Memory: 8 << 30, Space: 64 << 30,
				Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"br0"}}
		case "activate":
			return os.Rename(filepath.Join(state, "fake-incoming.json"), filepath.Join(state, "fake-container.json"))
		default:
			return errors.New("unexpected native step " + op)
		}
		return nil
	}
}

// measuredGuest is the container as the plan reads it on its owner: an
// 80 MiB memory limit and 200 MiB of data.
const measuredGuest = "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 80M\nlxc.rootfs.path = dir:/x/rootfs\n"

// owns makes the plan see guest on owner only.
func owns(t *testing.T, owner testPeer, others ...testPeer) {
	t.Helper()
	planHost(t, owner, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": measuredGuest}, []string{"guest"})
	for i, n := range others {
		planHost(t, n, "4000000", map[string]string{"br0": "02:00:00:00:00:b" + string(rune('1'+i))}, map[string]string{}, nil)
	}
}

// advancedMove is what the Advanced mode runs: prepare, check, move, as
// separate steps with the figures the administrator typed.
func advancedMove(t *testing.T, from, to testPeer, memory, archive, expanded uint64) {
	t.Helper()
	ctx := context.Background()
	q := Command{Node: from.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: to.id.NodeID, Memory: memory, Archive: archive, Expanded: expanded}
	must(t, from.s.prepareLXC(ctx, q, func(int, string) error { return nil }))
	workload, err := from.s.placementID("lxc", "guest", sourceWorkload(from.id.NodeID, "guest"))
	must(t, err)
	txn := uuid.NewString()
	_, err = from.s.preview(ctx, Command{Node: from.id.NodeID, Operation: "preview", Workload: workload, Destination: to.id.NodeID}, txn, nil)
	must(t, err)
	must(t, from.s.move(ctx, workload, to.id.NodeID, txn, func(int, string) error { return nil }))
}

// automatic plans from one server to another and, when asked, runs the
// Automatic move with the figures the page sends: the plan's own.
func automatic(t *testing.T, from, to testPeer, memory, archive, expanded uint64) (MovePlan, error) {
	t.Helper()
	ctx := context.Background()
	q := Command{Node: from.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: to.id.NodeID}
	p, err := from.s.makePlan(ctx, q)
	must(t, err)
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", memory, archive, expanded
	return p, from.s.autoMove(ctx, q, uuid.NewString(), func(int, string) error { return nil })
}

// onlyOwner checks that the workload may start on exactly one server.
func onlyOwner(t *testing.T, workload string, owner testPeer, all ...testPeer) {
	t.Helper()
	for _, n := range all {
		if got := n.s.ledger().MayStart(workload); got != (n.id.NodeID == owner.id.NodeID) {
			t.Fatalf("server %s may start the workload: %v (the owner should be %s)", n.id.NodeID, got, owner.id.NodeID)
		}
	}
}

func savedGuest(t *testing.T, n testPeer) Profile {
	t.Helper()
	p, err := n.s.savedProfile("lxc", "guest")
	must(t, err)
	if p == nil {
		t.Fatal("no saved profile")
	}
	return *p
}

// F-3: prepared and moved with Advanced figures (256 MiB memory, 1024 MiB
// archive, 2048 MiB unpacked), the workload is planned and moved again
// with Automatic from its new owner, which measures other figures. Then it
// moves back to the first server, and once more.
func TestMoveAgainWithAutomatic(t *testing.T) {
	a, b, c := againHosts(t)
	workload := sourceWorkload(a.id.NodeID, "guest")
	advancedMove(t, a, b, 256, 1024, 2048)
	onlyOwner(t, workload, b, a, b, c)

	owns(t, b, a, c)
	p, err := automatic(t, b, a, 80, 264, 264) // what the 0.9.22 page sent: the measured figures
	if !p.Ready || *p.MemoryMiB != 256 || *p.ArchiveMiB != 1024 || *p.ExpandedMiB != 2048 || p.MemoryFrom != "saved" {
		t.Fatalf("plan from the new owner: ready %v, %+v", p.Ready, p)
	}
	if p.Saved == nil || *p.Saved.MeasuredMemoryMiB != 80 || *p.Saved.MeasuredArchiveMiB != 264 || p.Saved.ArchiveMiB != 1024 {
		t.Fatalf("saved figures not shown: %+v", p.Saved)
	}
	if len(p.Ties) != 0 {
		t.Fatalf("ties: %+v", p.Ties)
	}
	if err != nil {
		t.Fatalf("second move (back to the first server) with Automatic: %v", err)
	}
	onlyOwner(t, workload, a, a, b, c)
	for _, n := range []testPeer{a, b} {
		if g := savedGuest(t, n).Guest; g.Memory != 256<<20 || g.Archive != 1024<<20 || g.Expanded != 2048<<20 {
			t.Fatalf("saved figures changed: %+v", g)
		}
	}

	// And again from the first server, also with Automatic.
	owns(t, a, b, c)
	if _, err := automatic(t, a, b, 80, 264, 264); err != nil {
		t.Fatalf("third move with Automatic: %v", err)
	}
	onlyOwner(t, workload, b, a, b, c)
}

// Case (b) and (c): A to B, B on to C, then C to A. A's saved profile lists
// only B, so A refuses C; the plan says so before Move is offered, nothing
// moves, and the way back through B works.
func TestMoveOnAndReturnFromAThirdServer(t *testing.T) {
	a, b, c := againHosts(t)
	workload := sourceWorkload(a.id.NodeID, "guest")
	advancedMove(t, a, b, 256, 1024, 2048)

	owns(t, b, a, c)
	if p, err := automatic(t, b, c, 80, 264, 264); err != nil || !p.Ready {
		t.Fatalf("move on to a third server: %v %+v", err, p)
	}
	onlyOwner(t, workload, c, a, b, c)
	if peers := savedGuest(t, b).Peers; len(peers) != 2 {
		t.Fatalf("B's approved servers: %v", peers)
	}

	owns(t, c, a, b)
	p, err := automatic(t, c, a, 256, 1024, 2048)
	if p.Ready || !checkFailed(p, "The destination accepts this workload from this server") {
		t.Fatalf("plan to a server that prepared it for another: %+v", p.Checks)
	}
	if err == nil || !strings.Contains(err.Error(), "the local owner must approve this additional destination") || !strings.Contains(err.Error(), "Nothing was moved") {
		t.Fatalf("return from a third server: %v", err)
	}
	onlyOwner(t, workload, c, a, b, c)

	// The hop that works: back to B, then from B to A.
	if p, err := automatic(t, c, b, 256, 1024, 2048); err != nil || !p.Ready {
		t.Fatalf("back to the server it came from: %v %+v", err, p.Checks)
	}
	onlyOwner(t, workload, b, a, b, c)
	owns(t, b, a, c)
	if p, err := automatic(t, b, a, 256, 1024, 2048); err != nil || !p.Ready {
		t.Fatalf("then on to the first server: %v %+v", err, p.Checks)
	}
	onlyOwner(t, workload, a, a, b, c)
}

// A workload that outgrew its saved storage limits is said in the plan, with
// the way out, and the plan is not ready; memory above the saved figure is
// said without refusing. The move itself still uses the saved figures.
func TestPlanSaysWhenTheWorkloadOutgrewItsSavedFigures(t *testing.T) {
	a, b, c := againHosts(t)
	advancedMove(t, a, b, 256, 1024, 2048)
	owns(t, b, a, c)
	// 1500 MiB of data now, and a 512 MiB memory limit.
	big := strings.Replace(measuredGuest, "80M", "512M", 1)
	planHost(t, b, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": big}, []string{"guest"})
	du := b.s.plan.native
	size := "1572864000"
	b.s.plan.native = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "du" {
			return size + "\t" + args[len(args)-1] + "\n" + size + "\ttotal", nil
		}
		return du(ctx, args...)
	}
	q := Command{Node: b.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: a.id.NodeID}
	p, err := b.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || *p.ArchiveMiB != 1024 || *p.MemoryMiB != 256 || len(p.Ties) != 2 {
		t.Fatalf("outgrown: ready %v, ties %+v", p.Ready, p.Ties)
	}
	storage, memory := p.Ties[0], p.Ties[1]
	if !storage.Refused || !strings.Contains(storage.What, "1500 MiB now") || !strings.Contains(storage.What, "1024 MiB archive, 2048 MiB unpacked") ||
		!strings.Contains(storage.Fix, "Manage → Moves → Move memory and storage limits") || !strings.Contains(storage.Fix, "Save increased limits") || !strings.Contains(storage.Fix, "on the destination") {
		t.Fatalf("storage tie: %+v", storage)
	}
	if memory.Refused || !strings.Contains(memory.What, "512 MiB") || !strings.Contains(memory.Fix, "uses the saved 256 MiB") {
		t.Fatalf("memory tie: %+v", memory)
	}
	if p.Saved == nil || *p.Saved.MeasuredMemoryMiB != 512 || p.Saved.MeasuredMemoryFrom != "limit" || *p.Saved.MeasuredArchiveMiB != withMargin(1500) {
		t.Fatalf("measured figures: %+v", p.Saved)
	}
	// The plan is refused: no record numbers in its texts, and the advice
	// does not say a server passes every check (LR-015 W-1, W-2b).
	for _, tie := range p.Ties {
		if strings.Contains(tie.What+tie.Fix, "OL-") || strings.Contains(tie.What+tie.Fix, "D-0") {
			t.Fatalf("record number in a plan text: %+v", tie)
		}
	}
	if g := p.Suggestion; g == nil || g.Pick == "" || strings.Contains(g.Why, "pass every check") || strings.Contains(g.Why, "passes every check") ||
		!strings.Contains(g.Why, "every destination check") || !strings.HasSuffix(g.Why, "It would be suitable once the refused item above is fixed") {
		t.Fatalf("suggestion while the plan is refused: %+v", g)
	}

	// Raised on this server with the existing action: the storage tie goes,
	// the memory tie stays and does not refuse. Then the destination, which
	// kept the old limits, refuses, and says which figures differ.
	must(t, b.s.increaseStorage(context.Background(), Command{Workload: sourceWorkload(a.id.NodeID, "guest"), Archive: 2048, Expanded: 2048}))
	p, err = b.s.makePlan(context.Background(), q)
	must(t, err)
	if !p.Ready || len(p.Ties) != 1 || p.Ties[0].Refused || *p.ArchiveMiB != 2048 {
		t.Fatalf("after raising the limits here: ready %v, %+v", p.Ready, p.Ties)
	}
	if g := p.Suggestion; g == nil || !strings.Contains(g.Why, "pass every check") || strings.Contains(g.Why, "suitable once") {
		t.Fatalf("suggestion once nothing refuses: %+v", g)
	}
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", 512, withMargin(1500), withMargin(1500)
	err = b.s.autoMove(context.Background(), q, uuid.NewString(), func(int, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "existing profile uses different budgets: this server saved 256 MiB memory, 1024 MiB archive and 2048 MiB expanded for it, the request asked for 256, 2048 and 2048 MiB") {
		t.Fatalf("destination with the old limits: %v", err)
	}
	onlyOwner(t, sourceWorkload(a.id.NodeID, "guest"), b, a, b, c)
	// Raised there too, the move goes.
	must(t, a.s.increaseStorage(context.Background(), Command{Workload: sourceWorkload(a.id.NodeID, "guest"), Archive: 2048, Expanded: 2048}))
	must(t, b.s.autoMove(context.Background(), q, uuid.NewString(), func(int, string) error { return nil }))
	onlyOwner(t, sourceWorkload(a.id.NodeID, "guest"), a, a, b, c)
}

// The refusal for a real difference stays, and says which kind it is.
func TestExistingProfileRefusalSaysWhich(t *testing.T) {
	old := Profile{ID: "w", Kind: "lxc", Name: "guest", Peers: []string{"p"}, Definition: "/d", Data: "/r", Template: "/t",
		Guest: migration.Guest{Memory: 256 << 20, Archive: 1024 << 20, Expanded: 2048 << 20, Network: "br0", MAC: "02:00:00:00:00:07"}}
	budgets := old
	budgets.Guest.Memory, budgets.Guest.Archive, budgets.Guest.Expanded = 80<<20, 608<<20, 608<<20
	if err := profileDifference(budgets, old); err == nil || err.Error() != "existing profile uses different budgets: this server saved 256 MiB memory, 1024 MiB archive and 2048 MiB expanded for it, the request asked for 80, 608 and 608 MiB" {
		t.Fatalf("budgets only: %v", err)
	}
	for _, change := range []func(*Profile){
		func(p *Profile) { p.Guest.Network = "br1" },
		func(p *Profile) { p.Guest.MAC = "02:00:00:00:00:08" },
		func(p *Profile) { p.Data = "/elsewhere" },
		func(p *Profile) { p.Template = "/other"; p.Guest.Memory = 1 << 20 },
	} {
		p := old
		change(&p)
		if err := profileDifference(p, old); err == nil || err.Error() != "existing profile uses different local settings" {
			t.Fatalf("settings: %v", err)
		}
	}
}

// Automatic uses the saved figures whatever the page sends, for a Compose
// project too; with no saved profile it uses what the page sent.
func TestAutoMoveUsesSavedFiguresServerSide(t *testing.T) {
	a := newPeer(t, 1)
	dest := "22222222-2222-4222-8222-222222222222"
	var got []Command
	a.s.plan = &planHooks{steps: &moveSteps{
		prepare: func(_ context.Context, c Command, _ func(int, string) error) error {
			got = append(got, c)
			return errors.New("stop here")
		},
	}}
	run := func(kind string) Command {
		got = nil
		q := Command{Node: a.id.NodeID, Operation: "auto-move", Kind: kind, Name: "app", Destination: dest, Memory: 80, Archive: 608, Expanded: 608}
		_ = a.s.autoMove(context.Background(), q, "txn", func(int, string) error { return nil })
		if len(got) != 1 {
			t.Fatalf("prepare calls: %d", len(got))
		}
		return got[0]
	}
	if c := run("compose"); c.Memory != 80 || c.Archive != 608 || c.Expanded != 608 {
		t.Fatalf("without a saved profile: %+v", c)
	}
	pool := a.s.Config.PoolMountPath()
	saved := Profile{ID: composeID(a.id.NodeID, "app"), Kind: "compose", Name: "app", Peers: []string{dest},
		Data: filepath.Join(pool, "nodecontrol-apps", "x"), Definition: filepath.Join(pool, "appdata", "compose_app", "compose.yaml"),
		Template: filepath.Join(a.s.Config.StateDir, "templates", "t.yaml"),
		Guest:    migration.Guest{Kind: "compose", Name: "app", Memory: 256 << 20, Archive: 1024 << 20, Expanded: 2048 << 20, Network: "lo"}}
	raw, _ := json.Marshal([]Profile{saved})
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "profiles.json"), raw, 0o600))
	if c := run("compose"); c.Memory != 256 || c.Archive != 1024 || c.Expanded != 2048 || c.Operation != "prepare-compose" {
		t.Fatalf("with a saved Compose profile: %+v", c)
	}
	// Another workload of the same name but another kind is not this one.
	if c := run("lxc"); c.Memory != 80 {
		t.Fatalf("an LXC container named like the project: %+v", c)
	}
}

// A destination that has nothing to say about other sources sends the same
// answer as before; a missing field reads as not known.
func TestPlanFactsOtherSourceIsOptional(t *testing.T) {
	raw, _ := json.Marshal(planFacts{Reasons: []string{}, PortsInUse: []string{}})
	if strings.Contains(string(raw), "other_source") {
		t.Fatalf("new field sent when false: %s", raw)
	}
	var f planFacts
	must(t, json.Unmarshal([]byte(`{"reasons":[],"mos":"0.6.3","tags":[]}`), &f))
	if f.OtherSource || len(planChecks(nil, f, MovePlan{Kind: "lxc", Name: "guest"})) != 9 {
		t.Fatal("an older destination's answer changed the plan")
	}
}

// MOS's snapshots of a container (OL-070, D-086): the plan and the move
// check say how many there are and what happens to them; a link named snaps
// is a refusing line.
func TestPlanSaysWhatHappensToSnapshots(t *testing.T) {
	a, b, c := againHosts(t)
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	for _, tie := range p.Ties {
		if strings.Contains(tie.What, "snapshot") {
			t.Fatalf("no snapshots, but a line: %+v", tie)
		}
	}
	lxc, _ := a.s.plan.native(context.Background(), "lxc-config")
	for _, snap := range []string{"snap0", "snap1"} {
		must(t, os.MkdirAll(filepath.Join(lxc, "guest", "snaps", snap, "rootfs"), 0o700))
	}
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	found := false
	for _, tie := range p.Ties {
		if strings.HasPrefix(tie.What, "2 MOS snapshots of the container") {
			found = true
			if tie.Refused || !strings.Contains(tie.Fix, "do not move with the container") || !strings.Contains(tie.Fix, "retained data") ||
				!strings.Contains(tie.Fix, "deletes them") {
				t.Fatalf("snapshot line: %+v", tie)
			}
		}
	}
	if !found || !p.Ready {
		t.Fatalf("plan with snapshots: ready %v, %+v", p.Ready, p.Ties)
	}
	// A link named snaps: refused in the plan, not followed.
	must(t, os.RemoveAll(filepath.Join(lxc, "guest", "snaps")))
	must(t, os.Symlink(testutil.TempDir(t), filepath.Join(lxc, "guest", "snaps")))
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || !strings.Contains(p.Ties[len(p.Ties)-1].What, "a snaps entry in the container's folder that is a link") {
		t.Fatalf("plan with a link named snaps: ready %v, %+v", p.Ready, p.Ties)
	}
	_ = c

	// The move check says it too, from the prepared profile's folder.
	must(t, os.Remove(filepath.Join(lxc, "guest", "snaps")))
	ctx := context.Background()
	must(t, a.s.prepareLXC(ctx, Command{Node: a.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}, func(int, string) error { return nil }))
	profile := savedGuest(t, a)
	must(t, os.MkdirAll(filepath.Join(filepath.Dir(profile.Definition), "snaps", "snap0"), 0o700))
	message, err := a.s.preview(ctx, Command{Node: a.id.NodeID, Operation: "preview", Workload: profile.ID, Destination: b.id.NodeID}, uuid.NewString(), nil)
	must(t, err)
	if !strings.Contains(message, "It has 1 MOS snapshot; they do not move with it") || !strings.Contains(message, "removing the retained data deletes them") {
		t.Fatal(message)
	}
}

func TestSnapshotCount(t *testing.T) {
	dir := testutil.TempDir(t)
	if n, err := snapshotCount(dir); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	must(t, os.MkdirAll(filepath.Join(dir, "snaps", "snap0"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "snaps", "stray"), nil, 0o600))
	must(t, os.Symlink(dir, filepath.Join(dir, "snaps", "linked")))
	if n, err := snapshotCount(dir); n != 1 || err != nil {
		t.Fatal("only real folders count", n, err)
	}
	must(t, os.RemoveAll(filepath.Join(dir, "snaps")))
	must(t, os.WriteFile(filepath.Join(dir, "snaps"), nil, 0o600))
	if n, _ := snapshotCount(dir); n != snapshotsNotAFolder {
		t.Fatal("a file named snaps", n)
	}
	if words := snapshotWords(1); words != "1 MOS snapshot" {
		t.Fatal(words)
	}
}
