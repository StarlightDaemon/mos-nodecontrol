package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// Placement tags and rules (F-09, D-067): a rule refuses or leaves a
// workload where it is; it never moves, starts or stops anything.

func TestTagsAndRulesAreChecked(t *testing.T) {
	if got, err := CleanTags([]string{"ssd", " gpu ", "ssd", ""}); err != nil || strings.Join(got, ",") != "gpu,ssd" {
		t.Fatalf("clean: %v %v", got, err)
	}
	for _, bad := range [][]string{{"SSD"}, {"-x"}, {strings.Repeat("a", 25)}, {"a b"}} {
		if _, err := CleanTags(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	many := []string{}
	for i := range MaxTags + 1 {
		many = append(many, fmt.Sprintf("t%d", i))
	}
	if _, err := CleanTags(many); err == nil {
		t.Fatal("accepted too many tags")
	}
	r := Rule{Needs: []string{"gpu", "ssd"}, Avoid: []string{"ups"}}
	if why := unmet(r, []string{"gpu", "ssd"}); why != "" {
		t.Fatal(why)
	}
	if why := unmet(r, []string{"gpu", "ups"}); why != "the destination lacks ssd; the destination has ups, which this workload avoids" {
		t.Fatal(why)
	}
	if why := unmet(r, nil); !strings.Contains(why, "does not report placement tags") {
		t.Fatal(why)
	}
	if why := unmet(Rule{}, nil); why != "" {
		t.Fatal("an empty rule refused", why)
	}
}

func TestTagsAreSetByAnAdministratorAndAskedSigned(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	routeAll(a, b)
	desk, record := adminDesk(t, b)
	if r := desk(desktopRequest{Action: "tags-set", Tags: []string{"Bad tag"}}); r.Code == 200 {
		t.Fatalf("bad tags accepted: %s", r.Body)
	}
	if r := desk(desktopRequest{Action: "tags-set", Tags: []string{"ssd", "gpu"}}); r.Code != 200 {
		t.Fatalf("tags-set: %d %s", r.Code, r.Body)
	}
	if got := strings.Join(ReadTags(b.s.Config.StateDir), ","); got != "gpu,ssd" {
		t.Fatal(got)
	}
	info, err := os.Stat(filepath.Join(b.s.Config.StateDir, TagsFile))
	must(t, err)
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("tags file mode %v", info.Mode())
	}
	if len(recorded(record)) != 1 || recorded(record)[0] != "tags-changed:administrator::gpu,ssd" {
		t.Fatalf("record: %v", recorded(record))
	}
	// The destination's tags reach a with a signed answer; unsigned is refused.
	if got := a.s.destinationTags(context.Background(), b.id.NodeID); strings.Join(got, ",") != "gpu,ssd" {
		t.Fatalf("asked: %v", got)
	}
	if code, _, _ := deliver(b, a.id.NodeID, "tags", []byte(`{}`), ""); code != http.StatusForbidden {
		t.Fatalf("unsigned tags request: %d", code)
	}
	// A rule on a: needs gpu (met), then needs nvme (not met).
	deskA, recordA := adminDesk(t, a)
	if r := deskA(desktopRequest{Action: "rule-set", Ref: "lxc/web", Needs: []string{"gpu"}, Avoid: []string{"gpu"}}); r.Code == 200 {
		t.Fatal("needed and avoided at once was accepted")
	}
	if r := deskA(desktopRequest{Action: "rule-set", Ref: "../x", Needs: []string{"gpu"}}); r.Code == 200 {
		t.Fatal("a bad workload reference was accepted")
	}
	if r := deskA(desktopRequest{Action: "rule-set", Ref: "lxc/web", Needs: []string{"gpu"}}); r.Code != 200 {
		t.Fatalf("rule-set: %s", r.Body)
	}
	must(t, a.s.checkRule(context.Background(), "lxc/web", b.id.NodeID))
	must(t, a.s.checkRule(context.Background(), "lxc/other", b.id.NodeID))
	deskA(desktopRequest{Action: "rule-set", Ref: "lxc/web", Needs: []string{"nvme"}, Avoid: []string{"ups"}})
	if err := a.s.checkRule(context.Background(), "lxc/web", b.id.NodeID); err == nil || err.Error() != "placement rule not met: the destination lacks nvme" {
		t.Fatal(err)
	}
	if got := strings.Join(recorded(recordA), "|"); got != "rule-changed:administrator:lxc/web:needs gpu|rule-changed:administrator:lxc/web:needs nvme avoid ups" {
		t.Fatal(got)
	}
	// The local view lists both, and a server that does not answer as null.
	rec := httptest.NewRecorder()
	a.s.ServePlacement(rec, httptest.NewRequest("GET", "/placement", nil))
	var view PlacementView
	must(t, json.Unmarshal(rec.Body.Bytes(), &view))
	if strings.Join(view.Servers[b.id.NodeID], ",") != "gpu,ssd" || view.Rules["lxc/web"].Needs[0] != "nvme" || len(view.Tags) != 0 {
		t.Fatalf("view: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"tags":[]`) {
		t.Fatalf("no tags must read as an empty list: %s", rec.Body)
	}
	// A server that is not answering is not asked (candidate review M-09):
	// it reads as not reported, and the view comes at once.
	a.s.Away = AwayFrom(func(context.Context) ([]federation.Observation, error) {
		peers, err := federation.Peers(a.s.Config.StateDir)
		var out []federation.Observation
		for _, p := range peers {
			seen := time.Now().Add(-time.Minute)
			out = append(out, federation.Observation{Peer: p, LastSeen: &seen})
		}
		return out, err
	})
	rec = httptest.NewRecorder()
	a.s.ServePlacement(rec, httptest.NewRequest("GET", "/placement", nil))
	view = PlacementView{}
	must(t, json.Unmarshal(rec.Body.Bytes(), &view))
	if tags, ok := view.Servers[b.id.NodeID]; !ok || tags != nil {
		t.Fatalf("an offline server was asked: %s", rec.Body)
	}
	a.s.Away = nil
	// An empty rule removes it.
	deskA(desktopRequest{Action: "rule-set", Ref: "lxc/web"})
	rules, err := a.s.rules()
	must(t, err)
	if _, ok := rules["lxc/web"]; ok {
		t.Fatal("empty rule kept")
	}
	// A destination that does not answer counts as not met.
	deskA(desktopRequest{Action: "rule-set", Ref: "lxc/web", Needs: []string{"gpu"}})
	if err := a.s.checkRule(context.Background(), "lxc/web", "no-such-node"); err == nil || !strings.Contains(err.Error(), "does not report") {
		t.Fatal(err)
	}
}

// An evacuation leaves a workload whose rule the destination does not meet
// where it is, names it, and moves the others.
func TestEvacuationLeavesRuleBoundWorkloadsAndNamesThem(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	first, second := uuid.NewString(), uuid.NewString()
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
	b.s.native = func(_ runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 1 << 20, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		case "prepare", "activate":
		default:
			return fmt.Errorf("unexpected destination call %s", op)
		}
		return nil
	}
	ps, err := a.s.profiles()
	must(t, err)
	var kind string
	for _, p := range ps {
		if p.ID == second {
			kind = p.Kind
		}
	}
	_, err = a.s.saveRule(kind+"/second", []string{"gpu"}, nil)
	must(t, err)
	task := tasks.Task{ID: uuid.NewString(), Actor: "local-console"}
	run := func(op, workload string) (string, error) {
		payload, err := json.Marshal(Command{Node: a.id.NodeID, Operation: op, Workload: workload, Destination: b.id.NodeID})
		must(t, err)
		var journal []string
		err = a.s.Execute(context.Background(), task, string(payload), func(_ int, message string) error {
			journal = append(journal, message)
			return nil
		})
		return strings.Join(journal, "\n"), err
	}
	// An unreadable rule book cannot turn every workload into an
	// unrestricted one, even during a batch.
	path := filepath.Join(a.s.Config.StateDir, RulesFile)
	good, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, good[:len(good)-1], 0600))
	for _, op := range []string{"move", "preview", "evacuate"} {
		id := first
		if op == "evacuate" {
			id = ""
		}
		if _, err := run(op, id); err == nil || !strings.Contains(err.Error(), errPlacementRules.Error()) {
			t.Fatalf("missing placement error for %s: %v", op, err)
		}
		if len(fences) != 0 || !a.s.ledger().MayStart(first) || !a.s.ledger().MayStart(second) {
			t.Fatalf("invalid placement affected an owner during %s", op)
		}
	}
	must(t, os.WriteFile(path, good, 0600))

	// A single move of the rule-bound workload is refused before anything.
	if _, err := run("move", second); err == nil || !strings.Contains(err.Error(), "placement rule not met: the destination lacks gpu") {
		t.Fatal(err)
	}
	if fences[second] != 0 || !a.s.ledger().MayStart(second) {
		t.Fatal("a refused move changed the source")
	}
	if _, err := run("preview", second); err == nil || !strings.Contains(err.Error(), "placement rule not met") {
		t.Fatal(err)
	}
	log, err := run("evacuate", "")
	must(t, err)
	if !strings.Contains(log, "1 moved") || !strings.Contains(log, "Finished with 1 workload not moved: second (placement rule not met: the destination lacks gpu).") {
		t.Fatal(log)
	}
	if fences[first] != 1 || fences[second] != 0 || !a.s.ledger().MayStart(second) || a.s.ledger().MayStart(first) {
		t.Fatal("wrong workloads moved", fences)
	}
}

func TestPlanShowsThePlacementRule(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	guest := "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:07\nlxc.cgroup2.memory.max = 256M\nlxc.rootfs.path = dir:/x/rootfs\n"
	planHost(t, a, "4000000", map[string]string{"br0": "02:00:00:00:00:a1"}, map[string]string{"guest": guest}, []string{"guest"})
	planHost(t, b, "4000000", map[string]string{"lo": "00:00:00:00:00:00", "br0": "02:00:00:00:00:b1"}, map[string]string{}, nil)
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	_, err := a.s.saveRule("lxc/guest", []string{"gpu"}, nil)
	must(t, err)
	p, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	last := p.Checks[len(p.Checks)-1]
	if p.Ready || last.OK || last.What != "The destination meets the workload's placement rule" || last.Detail != "needs gpu: the destination lacks gpu" {
		t.Fatalf("plan: ready %v, %+v", p.Ready, last)
	}
	_, err = b.s.saveTags([]string{"gpu"})
	must(t, err)
	p, err = a.s.makePlan(context.Background(), q)
	must(t, err)
	if last = p.Checks[len(p.Checks)-1]; !p.Ready || !last.OK || last.Detail != "needs gpu" {
		t.Fatalf("plan with the tag: ready %v, %+v", p.Ready, last)
	}
	_, err = a.s.saveRule("lxc/guest", nil, []string{"avoid"})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(b.s.Config.StateDir, TagsFile), []byte(`{"version":1,"tags":["avoid"],"tags":[]}`), 0600))
	p, err = a.s.makePlan(t.Context(), q)
	must(t, err)
	if p.Ready || p.Suggestion == nil || p.Suggestion.Pick != "" || len(p.Suggestion.Ranked) != 0 || !strings.Contains(p.Checks[len(p.Checks)-1].Detail, "does not report") {
		t.Fatal("destination with ambiguous tags recommended")
	}
	if err := a.s.checkRule(t.Context(), "lxc/guest", b.id.NodeID); err == nil || !strings.Contains(err.Error(), "does not report") {
		t.Fatal("unverifiable signed tags met an avoidance rule")
	}
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, RulesFile), []byte(`{}`), 0600))
	p, err = a.s.makePlan(t.Context(), q)
	must(t, err)
	if p.Ready || p.Suggestion != nil || p.Blocked != errPlacementRules.Error() {
		t.Fatal("missing placement storage warning")
	}
}
