package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func evacuationNetwork(t *testing.T, n testPeer) {
	t.Helper()
	n.s.plan.net = testutil.TempDir(t)
	testutil.WriteFile(t, filepath.Join(n.s.plan.net, "guestnet", "address"), "02:00:00:00:00:05\n")
}

func evacuationPair(t *testing.T) (testPeer, testPeer, string, string, map[string]int) {
	t.Helper()
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	a.s.plan.native = func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "virsh --readonly --connect qemu:///system list --all --name" {
			t.Fatalf("unexpected VM command %q", args)
		}
		return "vm-two\nvm-one", nil
	}
	first, second := uuid.NewString(), uuid.NewString()
	// The service processes profiles in UUID order.
	if second < first {
		first, second = second, first
	}
	for _, nodes := range [][2]testPeer{{a, b}, {b, a}} {
		n := nodes[0]
		evacuationNetwork(t, n)
		fixture(t, n, nodes[1], first)
		ps, err := n.s.profiles()
		must(t, err)
		other := ps[0]
		other.ID, other.Name = second, "second"
		if n.id == b.id {
			other.Name = "renamed"
		}
		other.Data = filepath.Join(n.s.Config.PoolMountPath(), other.Name, "rootfs")
		other.Definition = filepath.Join(n.s.Config.PoolMountPath(), other.Name, "config")
		other.Guest.MAC = "02:00:00:00:00:02"
		must(t, n.s.saveProfiles(append(ps, other)))
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	for _, id := range []string{first, second} {
		must(t, a.s.ledger().Adopt(id))
	}
	a.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		body := "[]"
		if r.URL.Path == "/api/v1/docker/containers/json" {
			body = `[{"Names":["/solo"],"State":"running"},
                {"Names":["/orphan"],"State":"running","Labels":{"com.docker.compose.project":"compose_other"}},
                {"Names":["/member"],"State":"running","Labels":{"com.docker.compose.project":"compose_site"}}]`
		}
		if r.URL.Path == "/api/v1/docker/mos/compose/stacks" {
			body = `[{"name":"site","running":true}]`
		}
		if r.URL.Path == "/api/v1/lxc/containers" {
			body = `[{"name":"guest","state":"RUNNING"},{"name":"second","state":"RUNNING"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	must(t, a.s.Federation.Inventory.Unlock("fixture"))

	fences := map[string]int{}
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, _ any) error {
		switch op {
		case "source-check":
		case "quarantine":
			fences[g.Workload]++
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("fixture"), 0600)
		default:
			return fmt.Errorf("unexpected source call %s", op)
		}
		return nil
	}
	return a, b, first, second, fences
}

// Exercise the GUI task executor with a real authenticated peer transport and
// durable ledgers. The native engines and their capacity readings are simulated.
func TestEvacuationPlansBeforeCutoverAndRecovers(t *testing.T) {
	a, b, first, second, fences := evacuationPair(t)
	// Each profile asks for 100 bytes of memory and 8192 bytes of disk.
	var memory, space uint64 = 150, 16384
	failActivation := true
	b.s.native = func(_ runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: memory, Space: space, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		case "prepare":
		case "activate":
			if g.Workload == first && failActivation {
				return errors.New("injected activation failure")
			}
		default:
			return fmt.Errorf("unexpected destination call %s", op)
		}
		return nil
	}
	task := tasks.Task{ID: uuid.NewString(), Actor: "local-console"}
	run := func(op, workload string) (string, error) {
		t.Helper()
		payload, err := json.Marshal(Command{Node: a.id.NodeID, Operation: op, Workload: workload, Destination: b.id.NodeID})
		must(t, err)
		var journal []string
		last := 0
		err = a.s.Execute(context.Background(), task, string(payload), func(percent int, message string) error {
			if percent < last {
				return errors.New("task progress went backwards")
			}
			last = percent
			journal = append(journal, message)
			return nil
		})
		return strings.Join(journal, "\n"), err
	}
	for _, workload := range []string{first, second} {
		_, err := run("preview", workload)
		must(t, err)
	}
	blocked := func(reason string) {
		t.Helper()
		for _, op := range []string{"preview-evacuation", "evacuate"} {
			log, err := run(op, "")
			if !strings.Contains(log, reason) {
				t.Fatalf("%s hid placement failure: %s (%v)", op, log, err)
			}
			// A preview that found a failed check was made: it ends without
			// an error and says what an evacuation would do. The evacuation
			// itself is refused.
			if op == "evacuate" {
				if err == nil || !strings.Contains(err.Error(), "No new moves started") {
					t.Fatalf("evacuate accepted placement failure: %s (%v)", log, err)
				}
			} else if err != nil || !strings.Contains(log, "an evacuation started now would move nothing. Placement checks failed for ") || strings.Contains(log, "Planned moves") {
				t.Fatalf("preview with a failed check: %s (%v)", log, err)
			}
			on, err := a.s.maintenance()
			must(t, err)
			if on || len(fences) != 0 || !a.s.ledger().MayStart(first) || !a.s.ledger().MayStart(second) {
				t.Fatal("placement refusal changed source state")
			}
		}
	}
	originalClient := a.s.clientFor
	a.s.clientFor = func(id string) (*http.Client, string, error) {
		client, base, err := originalClient(id)
		if err != nil {
			return nil, "", err
		}
		transport := client.Transport
		client.Transport = browserMOS(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/v1/control/plan-placement" {
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
			}
			return transport.RoundTrip(req)
		})
		return client, base, nil
	}
	blocked("update the destination")
	a.s.clientFor = originalClient
	blocked("combined evacuation memory")
	memory, space = 200, 16383
	blocked("combined archive and expanded data")
	space = 16384
	log, err := run("preview-evacuation", "")
	must(t, err)
	if !strings.Contains(log, "second planned as renamed") || !strings.Contains(log, "Planned moves: 2. Excluded: 5.") ||
		!strings.Contains(log, "vm-one, vm-two") || !strings.Contains(log, "solo skipped (standalone Docker") ||
		!strings.Contains(log, "orphan skipped (no matching Compose") || strings.Contains(log, "member skipped") {
		t.Fatal(log)
	}
	_, err = run("evacuate", "")
	if err == nil || !strings.Contains(err.Error(), "injected activation failure") || fences[first] != 1 || fences[second] != 0 {
		t.Fatal("failed to defer remaining workload", err, fences)
	}
	// The stop names the workload it did not come to and says how to go on.
	const rest = "The evacuation stopped here. Not reached, unchanged on this server: second. Start the evacuation again to continue"
	if !strings.HasPrefix(err.Error(), "guest: ") || !strings.HasSuffix(err.Error(), rest) {
		t.Fatal("the stopped evacuation does not name what it left:", err)
	}
	log, err = run("preview-evacuation", "")
	if err == nil || !strings.Contains(log, "interrupted transfer") {
		t.Fatal(log, err)
	}
	task.ID = uuid.NewString()
	_, err = run("evacuate", "")
	if err == nil || fences[first] != 1 || fences[second] != 0 {
		t.Fatal("failed recovery should defer new moves", err, fences)
	}
	if !strings.HasPrefix(err.Error(), "recovering guest: ") || !strings.HasSuffix(err.Error(), rest) {
		t.Fatal("the stopped recovery does not name what it left:", err)
	}
	failActivation = false
	log, err = run("evacuate", "")
	must(t, err)
	if !strings.Contains(log, "1 recovered, 1 moved and 5 excluded") || !strings.Contains(log, "vm-one, vm-two") || fences[first] != 1 || fences[second] != 1 {
		t.Fatal(log, fences)
	}
	for _, id := range []string{first, second} {
		if !b.s.ledger().MayStart(id) || a.s.ledger().MayStart(id) {
			t.Fatal("incorrect final ownership")
		}
	}
}

// A stop at the last workload says so instead of naming an empty list.
func TestStoppedEvacuationAtItsLastWorkload(t *testing.T) {
	if got := notReached(nil); got != "The evacuation stopped here, at its last workload. Start the evacuation again to continue" {
		t.Fatal(got)
	}
	if got := notReached([]Profile{{Name: "web"}, {Name: "db"}}); got != "The evacuation stopped here. Not reached, unchanged on this server: web, db. Start the evacuation again to continue" {
		t.Fatal(got)
	}
}

func TestEvacuationVMInventoryUnavailable(t *testing.T) {
	s := &Service{}
	s.vm.Platform = func() (bool, bool) { return true, true }
	for _, raw := range []string{"", "duplicate\nduplicate", "unknown/format", "guest\tstatus"} {
		s.vm.Run = func(ctx context.Context, _ ...string) (string, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unbounded VM inventory")
			}
			if raw == "" {
				return "", errors.New("diagnostic must stay local")
			}
			return raw, nil
		}
		n, note := s.evacuationVMs(context.Background())
		if n != 0 || !strings.Contains(note, "inventory unavailable") || strings.Contains(note, "diagnostic") {
			t.Fatalf("unavailable VM inventory reported as empty or disclosed: %d %q", n, note)
		}
	}
}
