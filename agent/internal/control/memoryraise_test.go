package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// Raising a saved memory figure (OL-078, D-084). The local administrator's
// increase-storage action also takes an optional memory figure, increase
// only. Like the storage limits, it must be raised on the source and on a
// destination that already has the workload prepared.

// needsMoreMemory makes the plan on n see guest use 410 MiB, 512 MiB with
// the margin. Memory measured, not a limit: a container's memory limit is a
// saved setting, and changing it refuses preparation (OL-067).
func needsMoreMemory(t *testing.T, n testPeer) {
	t.Helper()
	usesMemory(t, n, 410)
}

func TestRaiseSavedMemoryOnBothServers(t *testing.T) {
	a, b, c := againHosts(t)
	workload := sourceWorkload(a.id.NodeID, "guest")
	advancedMove(t, a, b, 256, 1024, 2048)
	owns(t, b, a, c)
	needsMoreMemory(t, b)
	ctx := context.Background()
	q := Command{Node: b.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: a.id.NodeID}

	// The plan says so, without refusing, and says how to raise it.
	p, err := b.s.makePlan(ctx, q)
	must(t, err)
	if !p.Ready || len(p.Ties) != 1 || *p.MemoryMiB != 256 {
		t.Fatalf("plan with more memory than saved: ready %v, %+v", p.Ready, p.Ties)
	}
	if tie := p.Ties[0]; tie.Refused || !strings.Contains(tie.What, "512 MiB") ||
		!strings.Contains(tie.Fix, "raise the saved memory figure on this server") || !strings.Contains(tie.Fix, "Move memory and storage limits") ||
		!strings.Contains(tie.Fix, "on the destination too if it already has this workload prepared") {
		t.Fatalf("memory tie: %+v", tie)
	}

	// Raised on the source only: the plan uses the raised figure and says
	// that the destination saved a lower one, with both sets of figures and
	// where to raise it; Move is not offered (OL-082 note 5). A move sent
	// all the same refuses at preparation, saying which figures differ.
	// Nothing moves.
	must(t, b.s.increaseStorage(ctx, Command{Workload: workload, Archive: 1024, Expanded: 2048, Memory: 600}))
	p, err = b.s.makePlan(ctx, q)
	must(t, err)
	if p.Ready || len(p.Ties) != 0 || *p.MemoryMiB != 600 || p.Saved.MemoryMiB != 600 {
		t.Fatalf("plan after raising memory here: ready %v, memory %v, %+v", p.Ready, *p.MemoryMiB, p.Ties)
	}
	const lower = "The destination's saved limits for this workload cover this move"
	if !checkFailed(p, lower) {
		t.Fatalf("the plan does not say that the destination saved a lower figure: %+v", p.Checks)
	}
	for _, c := range p.Checks {
		if c.What == lower && (!strings.HasPrefix(c.Detail, "the destination saved 256 MiB memory, 1024 MiB archive and 2048 MiB unpacked data when it prepared this workload; this move asks for 600 MiB, 1024 MiB and 2048 MiB. Raise the lower ones on the destination (") ||
			!strings.Contains(c.Detail, "Move memory and storage limits")) {
			t.Fatalf("lower figures on the destination: %q", c.Detail)
		}
		if c.What != lower && !c.OK {
			t.Fatalf("another check failed: %+v", c)
		}
	}
	if g := p.Suggestion; g == nil || g.Pick == a.id.NodeID {
		t.Fatalf("the suggestion still picks the destination with lower figures: %+v", g)
	}
	if c := p.Checks[4]; c.What != "Enough free memory on the destination" || !strings.HasPrefix(c.Detail, "needs 600 MiB") {
		t.Fatalf("the destination's memory check does not use the raised figure: %+v", c)
	}
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", 512, 1024, 2048
	err = b.s.autoMove(ctx, q, uuid.NewString(), func(int, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "existing profile uses different budgets: this server saved 256 MiB memory, 1024 MiB archive and 2048 MiB expanded for it, the request asked for 600, 1024 and 2048 MiB") ||
		!strings.Contains(err.Error(), "Nothing was moved") {
		t.Fatalf("destination with the old memory figure: %v", err)
	}
	onlyOwner(t, workload, b, a, b, c)

	// The move check on an already prepared destination refuses too, before
	// anything stops, and says what to raise.
	_, err = b.s.preview(ctx, Command{Node: b.id.NodeID, Operation: "preview", Workload: workload, Destination: a.id.NodeID}, uuid.NewString(), nil)
	if err == nil || !strings.Contains(err.Error(), "raise the saved memory figure on the destination to at least 600 MiB (it saved 256 MiB)") {
		t.Fatalf("move check with the old memory figure on the destination: %v", err)
	}
	onlyOwner(t, workload, b, a, b, c)

	// Raised there too, the plan is ready again, the move goes, and both
	// keep the raised figure.
	must(t, a.s.increaseStorage(ctx, Command{Workload: workload, Archive: 1024, Expanded: 2048, Memory: 600}))
	q.Operation, q.Memory, q.Archive, q.Expanded = "plan", 0, 0, 0
	p, err = b.s.makePlan(ctx, q)
	must(t, err)
	if !p.Ready || checkFailed(p, lower) {
		t.Fatalf("plan with the figure raised on both servers: ready %v, %+v", p.Ready, p.Checks)
	}
	// A ready plan shows that the comparison was made, with both sets of
	// figures and nothing to do.
	passed := ""
	for _, c := range p.Checks {
		if c.What == lower && c.OK {
			passed = c.Detail
		}
	}
	if passed != "the destination saved 600 MiB memory, 1024 MiB archive and 2048 MiB unpacked data when it prepared this workload; this move asks for 600 MiB, 1024 MiB and 2048 MiB" {
		t.Fatalf("a ready plan does not list the saved limits as covering the move: %q in %+v", passed, p.Checks)
	}
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", 512, 1024, 2048
	must(t, b.s.autoMove(ctx, q, uuid.NewString(), func(int, string) error { return nil }))
	onlyOwner(t, workload, a, a, b, c)
	for _, n := range []testPeer{a, b} {
		if g := savedGuest(t, n).Guest; g.Memory != 600<<20 || g.Archive != 1024<<20 || g.Expanded != 2048<<20 {
			t.Fatalf("saved figures after the move: %+v", g)
		}
	}
}

func TestIncreaseStorageMemoryRules(t *testing.T) {
	source, target := newPeer(t, 1), newPeer(t, 2)
	pair(t, source, target)
	pair(t, target, source)
	workload := uuid.NewString()
	fixture(t, target, source, workload)
	ctx := context.Background()
	raise := func(archive, expanded, memory uint64) error {
		return target.s.increaseStorage(ctx, Command{Workload: workload, Archive: archive, Expanded: expanded, Memory: memory})
	}
	guest := func() (uint64, uint64, uint64) {
		p, err := target.s.profile(workload, source.id.NodeID)
		must(t, err)
		return p.Guest.Memory, p.Guest.Archive, p.Guest.Expanded
	}
	file := filepath.Join(target.s.Config.StateDir, "profiles.json")
	unchanged := func(why string, before []byte) {
		t.Helper()
		after, err := os.ReadFile(file)
		must(t, err)
		if string(after) != string(before) {
			t.Fatal(why)
		}
	}
	// The fixture saved 100 bytes of memory (1 MiB rounded up), 4096 bytes of each storage limit.
	must(t, raise(1, 1, 64)) // memory only; the storage limits sent as they are shown
	if m, a, e := guest(); m != 64<<20 || a != 1<<20 || e != 1<<20 {
		t.Fatalf("memory raise: %d %d %d", m, a, e)
	}
	before, err := os.ReadFile(file)
	must(t, err)
	must(t, raise(1, 1, 64)) // equal: no change
	unchanged("an equal memory figure rewrote the profile", before)
	err = raise(1, 1, 32)
	if err == nil || err.Error() != "the saved memory figure can only be raised: enter at least the saved 64 MiB" {
		t.Fatalf("lower memory figure: %v", err)
	}
	unchanged("a lower memory figure changed the profile", before)
	if raise(1, 1, 1<<30+1) == nil {
		t.Fatal("memory figure above the bound accepted")
	}
	// Storage only, as older pages and nodecontrol-ctl callers send it.
	must(t, raise(8, 16, 0))
	if m, a, e := guest(); m != 64<<20 || a != 8<<20 || e != 16<<20 {
		t.Fatalf("storage-only raise changed memory: %d %d %d", m, a, e)
	}
	// Memory only, storage limits sent as saved: storage untouched.
	must(t, raise(8, 16, 128))
	if m, a, e := guest(); m != 128<<20 || a != 8<<20 || e != 16<<20 {
		t.Fatalf("memory-only raise changed storage: %d %d %d", m, a, e)
	}
	// A linked server cannot raise it, as today for the storage limits.
	before, err = os.ReadFile(file)
	must(t, err)
	q := Command{Operation: "increase-storage", Key: uuid.NewString(), Node: target.id.NodeID, Workload: workload, Archive: 8, Expanded: 16, Memory: 4096}
	var reply tasks.Task
	if err := source.s.rpc(ctx, target.id.NodeID, "command", q, &reply); err == nil {
		t.Fatal("a linked server raised the saved memory figure")
	}
	unchanged("a linked server changed the profile", before)
}
