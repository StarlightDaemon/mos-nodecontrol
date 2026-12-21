package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

const reviewLXC = "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 256M\nlxc.rootfs.path = dir:/x/rootfs\n"

func reviewPeers(t *testing.T) (testPeer, testPeer, Command) {
	t.Helper()
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": reviewLXC}, []string{"guest"})
	planHost(t, b, "4000000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:b1"}, nil, nil)
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, RequestedBy: "admin"}
	a.s.plan.steps = &moveSteps{prepare: func(context.Context, Command, func(int, string) error) error { return errPrepared }}
	return a, b, q
}

var errPrepared = errors.New("test reached the first write")

func runReviewTask(t *testing.T, a testPeer, actor string, q Command) (MovePlan, error) {
	t.Helper()
	raw, err := json.Marshal(taskFor(t, a, actor, q))
	must(t, err)
	var plan MovePlan
	err = a.s.Execute(context.Background(), tasks.Task{ID: uuid.NewString(), Actor: actor}, string(raw), func(_ int, line string) error {
		if data, ok := strings.CutPrefix(line, PlanPrefix); ok {
			if strings.Contains(data, "lxc.rootfs.path") {
				t.Fatal("private configuration in task")
			}
			return json.Unmarshal([]byte(data), &plan)
		}
		return nil
	})
	return plan, err
}

func TestAutomaticMoveRejectsUnreviewedTask(t *testing.T) {
	a, _, q := reviewPeers(t)
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", 256, 264, 264
	if _, err := runReviewTask(t, a, "admin", q); err == nil || !strings.Contains(err.Error(), "Plan the move") || errors.Is(err, errPrepared) {
		t.Fatalf("missing review reached preparation or failed without guidance: %v", err)
	}
}

// A third administrator node asks the source for a plan and a move. It can
// drop its connection completely. The destination can reopen the source task.
// Only the runtime steps are doubles. Signed transport, queue, task storage,
// plan revalidation, progress and retry handling run as on installed nodes.
func TestReviewedMoveFromThirdNode(t *testing.T) {
	a, b, q := reviewPeers(t)
	c := newPeer(t, 3)
	link(t, a, c)
	routeAll(a, b, c)
	planHost(t, c, "4000000", map[string]string{"lo": "00:00:00:00:00:00"}, nil, nil)
	var starts atomic.Int32
	a.s.plan.steps = &moveSteps{
		prepare: func(_ context.Context, cmd Command, _ func(int, string) error) error {
			if cmd.review == nil || cmd.review.workload != sourceWorkload(a.id.NodeID, q.Name) || cmd.review.destination == "" {
				return errors.New("review lost in preparation")
			}
			return nil
		},
		check: func(context.Context, Command, string) (string, error) { return "checked", nil },
		move: func(_ context.Context, _, _, _ string, progress func(int, string) error) error {
			starts.Add(1)
			return progress(100, "simulated handover")
		},
	}
	send := func(cmd Command) tasks.Task {
		t.Helper()
		var task tasks.Task
		waitFor(t, func() bool { return c.s.rpc(context.Background(), a.id.NodeID, "command", cmd, &task) == nil })
		return task
	}
	read := func(n testPeer, task tasks.Task, want string) tasks.Detail {
		t.Helper()
		var d tasks.Detail
		waitFor(t, func() bool {
			must(t, n.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "detail", Name: task.ID}, &d))
			if d.State == "failed" && want != "failed" {
				t.Fatalf("failed task: %v", d.Events)
			}
			return d.State == want
		})
		if d.Actor != c.id.NodeID {
			t.Fatal("lost initiating node")
		}
		return d
	}
	q.Key = uuid.NewString()
	plan := read(c, send(q), "succeeded")
	var p MovePlan
	for _, event := range plan.Events {
		if row, ok := strings.CutPrefix(event.Detail, PlanPrefix); ok {
			must(t, json.Unmarshal([]byte(row), &p))
		}
	}
	if !id(p.ReviewID) {
		t.Fatal("no usable review")
	}
	q.Operation, q.Key, q.ReviewID, q.Memory, q.Archive, q.Expanded = "auto-move", uuid.NewString(), p.ReviewID, *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB
	job := send(q)
	done := read(b, job, "succeeded")
	if done.Workload != "lxc/guest" || done.Destination != b.id.NodeID || done.Progress != 100 {
		t.Fatalf("missing task summary: %+v", done.Task)
	}
	if send(q).ID != job.ID {
		t.Fatal("a lost response created a second task")
	}
	q.Key = uuid.NewString()
	again := read(b, send(q), "failed")
	if starts.Load() != 1 || !strings.Contains(again.Events[len(again.Events)-1].Detail, "Plan the move") {
		t.Fatal("review replay was not refused")
	}
}

func TestAutomaticMoveRequiresFreshDestination(t *testing.T) {
	a, b, q := reviewPeers(t)
	p, err := runReviewTask(t, a, "admin", q)
	must(t, err)
	if !p.Ready {
		t.Fatalf("unready plan: %+v", p)
	}
	if !id(p.ReviewID) {
		t.Fatalf("no review: %+v", p)
	}
	q.ReviewID = p.ReviewID
	testutil.WriteFile(t, filepath.Join(b.s.plan.proc, "meminfo"), "MemAvailable: 100 kB\n")
	q.Operation, q.Memory, q.Archive, q.Expanded = "auto-move", *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB
	if _, err = runReviewTask(t, a, "admin", q); err == nil || !strings.Contains(err.Error(), "Plan the move") || errors.Is(err, errPrepared) {
		t.Fatalf("capacity changed after preview: %v", err)
	}
}

func confirmReview(t *testing.T, a testPeer, actor string, q Command) Command {
	t.Helper()
	p, err := runReviewTask(t, a, actor, q)
	must(t, err)
	if !id(p.ReviewID) || p.ReviewUntil == "" || p.ArchiveMiB == nil || p.ExpandedMiB == nil {
		t.Fatalf("missing review: %+v", p)
	}
	q.Operation, q.ReviewID, q.DataRoot, q.Archive, q.Expanded = "auto-move", p.ReviewID, p.BindDirectory, *p.ArchiveMiB, *p.ExpandedMiB
	if p.MemoryMiB != nil {
		q.Memory = *p.MemoryMiB
	} else {
		q.Memory = 256
	}
	return q
}

func TestMoveReviewBoundToRequesterAndCommand(t *testing.T) {
	a, b, q := reviewPeers(t)
	c := newPeer(t, 3)
	pair(t, a, c)
	pair(t, c, a)
	routeAll(a, b, c)
	planHost(t, c, "4000000", map[string]string{"lo": "00:00:00:00:00:00"}, nil, nil)
	actor := c.id.NodeID
	move := confirmReview(t, a, actor, q)
	for _, mutate := range []func(*Command){
		func(x *Command) { x.Name = "other" }, func(x *Command) { x.Kind = "compose" }, func(x *Command) { x.Destination = actor },
		func(x *Command) { x.Node = actor }, func(x *Command) { x.Memory++ }, func(x *Command) { x.Archive++ },
		func(x *Command) { x.Expanded++ }, func(x *Command) { x.RequestedBy = "second" }, func(x *Command) { x.DataRoot = "data" },
		func(x *Command) { x.TargetName = "other" }, func(x *Command) { x.ReviewID = uuid.NewString() },
	} {
		x := move
		mutate(&x)
		if _, err := runReviewTask(t, a, actor, x); !errors.Is(err, errPlanRequired) {
			t.Fatalf("changed command: %v", err)
		}
	}
	for _, wrong := range []string{"admin", b.id.NodeID} {
		if _, err := runReviewTask(t, a, wrong, move); !errors.Is(err, errPlanRequired) {
			t.Fatalf("different actor: %v", err)
		}
	}
	// Fluctuations inside the accepted capacities do not invalidate it.
	testutil.WriteFile(t, filepath.Join(b.s.plan.proc, "meminfo"), "MemAvailable: 3900000 kB\n")
	b.s.plan.space--
	if _, err := runReviewTask(t, a, actor, move); !errors.Is(err, errPrepared) {
		t.Fatalf("valid confirmation: %v", err)
	}
	if _, err := runReviewTask(t, a, actor, move); !errors.Is(err, errPlanRequired) {
		t.Fatalf("reused plan: %v", err)
	}
}

func TestMoveReviewRejectsChangesBeforeWriting(t *testing.T) {
	for _, what := range []string{"definition", "network", "pool", "maintenance", "growth", "remount", "restart", "stopped", "source full", "unknown source"} {
		t.Run(what, func(t *testing.T) {
			a, b, q := reviewPeers(t)
			move := confirmReview(t, a, "admin", q)
			switch what {
			case "definition":
				base, err := a.s.plan.native(context.Background(), "lxc-config", "lxc.lxcpath")
				must(t, err)
				testutil.WriteFile(t, filepath.Join(base, "guest", "config"), reviewLXC+"#changed\n")
			case "network":
				testutil.WriteFile(t, filepath.Join(b.s.plan.net, "br0", "ifindex"), "20\n")
			case "pool":
				b.s.plan.space = 1
			case "maintenance":
				must(t, b.s.setMaintenance(true))
			case "growth":
				native := a.s.plan.native
				a.s.plan.native = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "du" {
						return "400000000\ttotal", nil
					}
					return native(ctx, args...)
				}
			case "remount":
				path := b.s.Config.MountInfoPath
				raw, err := os.ReadFile(path)
				must(t, err)
				testutil.WriteFile(t, path, strings.Replace(string(raw), "1:1", "1:2", 1))
			case "restart":
				a.s.reviews = moveReviews{}
			case "stopped":
				a.s.plan.inventory = func(context.Context) inventory.Snapshot {
					return inventory.Snapshot{Status: "ok", Items: []inventory.Workload{{Kind: "lxc", Name: "guest", State: "STOPPED"}}}
				}
			case "source full":
				a.s.plan.space = 1
			case "unknown source":
				a.s.plan.inventory = func(context.Context) inventory.Snapshot { return inventory.Snapshot{Status: "unavailable"} }
			}
			if _, err := runReviewTask(t, a, "admin", move); !errors.Is(err, errPlanChanged) && !errors.Is(err, errPlanRequired) {
				t.Fatalf("changed after review: %v", err)
			}
		})
	}
}

func TestMoveReviewSingleUseLifetimeAndBound(t *testing.T) {
	a, _, q := reviewPeers(t)
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	a.s.reviewSource(context.Background(), &p)
	now := time.Now()
	var reviews moveReviews
	reviews.issue("admin", q, &p, now)
	first := p.ReviewID
	q.Operation, q.Memory, q.Archive, q.Expanded, q.ReviewID = "auto-move", *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB, first
	if _, err = reviews.take("admin", q, now.Add(reviewLifetime)); !errors.Is(err, errPlanRequired) {
		t.Fatal("accepted at expiry")
	}
	for i := 1; i <= maxReviews; i++ {
		reviews.issue("admin", q, &p, now.Add(time.Duration(i)*time.Second))
	}
	if _, ok := reviews.items[first]; ok || len(reviews.items) != maxReviews {
		t.Fatal("unbounded review cache or oldest retained")
	}
	q.ReviewID = p.ReviewID
	results := make(chan error, 12)
	for i := 0; i < cap(results); i++ {
		go func() { _, err := reviews.take("admin", q, now.Add(3*time.Minute)); results <- err }()
	}
	got := 0
	for i := 0; i < cap(results); i++ {
		if <-results == nil {
			got++
		}
	}
	if got != 1 {
		t.Fatalf("%d confirmations", got)
	}
}

func TestComposeReviewChecksDigestPortsAndManualMemory(t *testing.T) {
	a, b, q := reviewPeers(t)
	q.Kind, q.Name = "compose", "app"
	digest := "one"
	a.s.plan.digest = func(context.Context, string) (string, bool, error) { return digest, true, nil }
	a.s.plan.compose = func(context.Context, composePlacement, string, string, string) (composeFiles, error) {
		return composeFiles{Spec: json.RawMessage(`{"services":{"web":{"image":"x@sha256:1","ports":[{"target":80,"published":"8080"}],"volumes":[]}},"volumes":[]}`)}, nil
	}
	b.s.plan.compose = func(context.Context, composePlacement, string, string, string) (composeFiles, error) {
		return composeFiles{}, nil
	}
	move := confirmReview(t, a, "admin", q)
	digest = "two"
	if _, err := runReviewTask(t, a, "admin", move); !errors.Is(err, errPlanChanged) {
		t.Fatalf("changed digest: %v", err)
	}
	move = confirmReview(t, a, "admin", q)
	testutil.WriteFile(t, filepath.Join(b.s.plan.proc, "net", "tcp6"), "header\n   0: 00000000000000000000000000000000:1F90 00000000000000000000000000000000:0000 0A\n")
	if _, err := runReviewTask(t, a, "admin", move); !errors.Is(err, errPlanChanged) {
		t.Fatalf("new port warning: %v", err)
	}
	move = confirmReview(t, a, "admin", q)
	move.Memory = 4096
	if _, err := runReviewTask(t, a, "admin", move); !errors.Is(err, errPlanChanged) && !errors.Is(err, errPlanRequired) {
		t.Fatalf("memory exceeds capacity: %v", err)
	}
	move = confirmReview(t, a, "admin", q)
	if _, err := runReviewTask(t, a, "admin", move); !errors.Is(err, errPrepared) {
		t.Fatalf("valid memory supplied: %v", err)
	}
}
