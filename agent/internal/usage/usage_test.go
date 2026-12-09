package usage

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const id1 = "1111111111111111111111111111111111111111111111111111111111111111"
const id2 = "2222222222222222222222222222222222222222222222222222222222222222"

func group(t *testing.T, root, rel string, usec, mem uint64) {
	t.Helper()
	d := filepath.Join(root, rel)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(d, "cpu.stat"), "usage_usec "+strconv.FormatUint(usec, 10)+"\nuser_usec 1\n")
	testutil.WriteFile(t, filepath.Join(d, "memory.current"), strconv.FormatUint(mem, 10)+"\n")
}

func TestUsageReadsGroupsAndNeverGuesses(t *testing.T) {
	root := testutil.TempDir(t)
	now := time.Unix(1_800_000_000, 0)
	listing := id1 + "\tweb-app-1\tcompose_web\n" + id2 + "\tweb-db-1\tcompose_web\n" + strings.Repeat("3", 64) + "\tsolo\t\nnot-an-id\tx\t\n"
	targets := append([]Target{LXC("guest"), LXC("gone")}, Docker(listing)...)
	c := New(Options{Root: root, Now: func() time.Time { return now }, List: func(context.Context) []Target { return targets }})
	group(t, root, "lxc.payload.guest", 1_000_000, 100<<20)
	group(t, root, "docker/"+id1, 0, 10<<20)
	group(t, root, "system.slice/docker-"+id2+".scope", 0, 20<<20)
	c.Sample(context.Background())
	got := map[string]Workload{}
	for _, w := range c.Answer() {
		got[w.Kind+"/"+w.Name] = w
	}
	if len(got) != 4 {
		t.Fatalf("answer: %+v", c.Answer())
	}
	if g := got["lxc/guest"]; g.CPU != nil || g.Memory == nil || *g.Memory != 100<<20 {
		t.Fatalf("first reading has no rate yet: %+v", g)
	}
	if g := got["lxc/gone"]; g.CPU != nil || g.Memory != nil {
		t.Fatalf("a missing group must be unknown, not zero: %+v", g)
	}
	if g := got["docker/solo"]; g.Memory != nil {
		t.Fatalf("solo has no group: %+v", g)
	}
	if g := got["compose/web"]; g.Memory == nil || *g.Memory != 30<<20 {
		t.Fatalf("a project sums its containers: %+v", g)
	}
	// 10 seconds later: half a core for the container.
	now = now.Add(10 * time.Second)
	group(t, root, "lxc.payload.guest", 6_000_000, 120<<20)
	c.Sample(context.Background())
	if g := c.Answer()[2]; g.Name != "gone" {
		t.Fatalf("sorted by kind and name: %+v", c.Answer())
	}
	for _, w := range c.Answer() {
		if w.Name == "guest" && (w.CPU == nil || *w.CPU != 0.5 || *w.Memory != 120<<20) {
			t.Fatalf("rate: %+v", w)
		}
	}
	// The counter goes back (the container restarted): no rate this round.
	now = now.Add(10 * time.Second)
	group(t, root, "lxc.payload.guest", 1000, 1<<20)
	c.Sample(context.Background())
	for _, w := range c.Answer() {
		if w.Name == "guest" && w.CPU != nil {
			t.Fatalf("a counter that went back gave a rate: %v", *w.CPU)
		}
	}
	// The listing is asked again only after a minute.
	targets = nil
	now = now.Add(10 * time.Second)
	c.Sample(context.Background())
	if len(c.Answer()) != 4 {
		t.Fatal("listed again too soon")
	}
	now = now.Add(time.Minute)
	c.Sample(context.Background())
	if len(c.Answer()) != 0 {
		t.Fatalf("not listed again: %+v", c.Answer())
	}
}

func TestCleanBoundsWhatAPeerSends(t *testing.T) {
	bad, huge, ok := -1.0, 1e9, 0.25
	in := []Workload{{Kind: "vm", Name: "x"}, {Kind: "lxc", Name: "../x"}, {Kind: "lxc", Name: "a", CPU: &bad}, {Kind: "lxc", Name: "b", CPU: &huge}, {Kind: "lxc", Name: "c", CPU: &ok}}
	out := Clean(in)
	if len(out) != 3 || out[0].CPU != nil || out[1].CPU != nil || *out[2].CPU != 0.25 {
		t.Fatalf("%+v", out)
	}
	many := make([]Workload, Max+10)
	for i := range many {
		many[i] = Workload{Kind: "lxc", Name: "w" + strconv.Itoa(i)}
	}
	if len(Clean(many)) != Max {
		t.Fatal("not bounded")
	}
}
