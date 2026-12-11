package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The plan ranks the linked servers that pass every check (D-068): advice,
// nothing more.
func TestPlanSuggestsADestination(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	for _, x := range []testPeer{b, c} {
		pair(t, a, x)
		pair(t, x, a)
	}
	routeAll(a, b, c)
	guest := "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 256M\nlxc.rootfs.path = dir:/x/rootfs\n"
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": guest}, []string{"guest"})
	// b has about 2 GB available, c about 3 GB.
	planHost(t, b, "2048000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:b1"}, map[string]string{}, nil)
	planHost(t, c, "3072000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:c1"}, map[string]string{}, nil)
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	// The first signed request records the signer, and each server's task
	// store opens on its pool by itself; after that a plan writes nothing.
	_, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	waitFor(t, func() bool { _, err := c.s.Jobs.Busy(); return err == nil })
	before := listTree(t, c.s.Config.PoolMountPath())
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	g := p.Suggestion
	if g == nil || g.Pick != c.id.NodeID || len(g.Ranked) != 2 || len(g.Left) != 0 || g.Ranked[0].MemoryAfterMiB != 3000-256 || g.Ranked[1].Node != b.id.NodeID {
		t.Fatalf("suggestion: %+v", g)
	}
	if !strings.Contains(g.Why, "of 2 servers that pass every check, it keeps the most memory free after the move (2744 MiB") {
		t.Fatal(g.Why)
	}
	if p.Destination != b.id.NodeID || !p.Ready {
		t.Fatal("the suggestion changed the plan's destination or outcome")
	}
	if after := listTree(t, c.s.Config.PoolMountPath()); after != before {
		t.Fatal("asking for the suggestion changed another server")
	}
	// A rule only c meets: b is left out with the reason, c is the only one.
	_, err = a.s.saveRule("lxc/guest", []string{"gpu"}, nil)
	must(t, err)
	_, err = c.s.saveTags([]string{"gpu"})
	must(t, err)
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	g = p.Suggestion
	if g.Pick != c.id.NodeID || len(g.Ranked) != 1 || len(g.Left) != 1 || g.Left[0].Node != b.id.NodeID || g.Left[0].Why != "placement rule not met: the destination lacks gpu" {
		t.Fatalf("with a rule: %+v", g)
	}
	if !strings.HasPrefix(g.Why, "the only linked server that passes every check") {
		t.Fatal(g.Why)
	}
	// A server that cannot be asked is left out and named; none passing says so.
	must(t, os.RemoveAll(filepath.Join(c.s.Config.StateDir, TagsFile)))
	c.s.Write.Forget()
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if g = p.Suggestion; g.Pick != "" || len(g.Ranked) != 0 || len(g.Left) != 2 || g.Why != "no linked server passes every check for this move" {
		t.Fatalf("none: %+v", g)
	}
	// The reason the request returned is said with it.
	for _, l := range g.Left {
		if l.Node == c.id.NodeID && l.Why != "could not be asked (workload controls are locked on that server)" {
			t.Fatalf("reason for the server that could not be asked: %q", l.Why)
		}
	}
}
