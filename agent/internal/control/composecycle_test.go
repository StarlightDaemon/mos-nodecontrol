package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// A Compose project moved between servers and back (lab finding F-4,
// OL-080). Three servers over the real signed transport. What is replaced:
//   - MOS's API: a small in-memory stand-in (stackMOS) that keeps each
//     stack's compose.yaml in MOS's AppData folder on the test pool and
//     whether it runs;
//   - compose_plan.py: the real one runs (runtime/compose_plan.py, plan()),
//     with only its native commands answered by composePlanWrapper (findmnt,
//     docker compose config, docker ps, docker image inspect) and the folder
//     walk started at the test folder;
//   - runtime.py: composeRuntime, a stand-in that keeps the real fence's
//     shape: the permission file goes at the fence, the stack stops, the data
//     and the volumes' contents go into the transfer folder, and activation
//     puts them back and writes the permission file.

const composeImage = "example/app@sha256:2222222222222222222222222222222222222222222222222222222222222222"

// composePlanWrapper runs the real compose_plan.plan() on its input.
const composePlanWrapper = `import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import compose_plan as cp, runtime as rt
q = json.load(sys.stdin)
pool = Path(q["pool"])
rt.SYSTEM_ROOT = pool.parents[1]
rt.mount_matches = lambda fd, p: True
def run(args, capture=False, **kw):
    if args[0] == "findmnt":
        return "ext4"
    if "config" in args:
        definition = Path(args[args.index("-f") + 1])
        model = definition.parent / "model.json"
        # The operator's own YAML: the model docker compose config would give,
        # kept beside it by the test. The plugin's JSON form is its own model.
        text = (model if model.exists() else definition).read_text()
        doc = json.loads(text)
        doc.setdefault("name", "compose_" + q["name"])
        return json.dumps(doc)
    if args[:2] == ["docker", "ps"]:
        return "web"
    if args[:2] == ["docker", "inspect"]:
        model = Path(q["appdata"]) / "compose_app" / "model.json"
        mounts = json.loads(model.read_text())["services"]["web"]["volumes"] if model.exists() else []
        return json.dumps([dict(Id="web", State={"Running": True}, Config={"Labels": {"com.docker.compose.service": "web"}},
            Mounts=[dict(Type="bind", Source=m["source"], Destination=m["target"], RW=True)
                    for m in mounts if m["type"]=="bind"])])
    if args[:3] == ["docker", "image", "inspect"]:
        return ""
    raise SystemExit("unexpected native command " + " ".join(args))
cp.run = run
try:
    print(json.dumps(cp.plan(q)))
except cp.Refusal as exc:
    sys.exit(str(exc))
`

// stackMOS answers the MOS API calls the plugin makes for Compose stacks.
type stackMOS struct {
	mu      sync.Mutex
	appdata string
	running map[string]bool
}

func (m *stackMOS) stackFile(name string) string {
	return filepath.Join(m.appdata, "compose_"+name, "compose.yaml")
}

func (m *stackMOS) RoundTrip(req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	reply := func(code int, v any) (*http.Response, error) {
		raw, _ := json.Marshal(v)
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(raw)), Header: http.Header{}, Request: req}, nil
	}
	path := strings.TrimPrefix(req.URL.Path, "/api/v1")
	switch {
	case req.Method == "GET" && path == "/mos/settings/docker":
		return reply(200, map[string]string{"AppData": m.appdata})
	case req.Method == "GET" && path == "/docker/mos/compose/templates":
		installed := []string{}
		entries, _ := os.ReadDir(m.appdata)
		for _, e := range entries {
			if name, ok := strings.CutPrefix(e.Name(), "compose_"); ok {
				installed = append(installed, name)
			}
		}
		return reply(200, map[string][]string{"Installed": installed, "Removed": {}})
	case req.Method == "GET" && strings.HasPrefix(path, stackPath):
		name := strings.TrimPrefix(path, stackPath+"/")
		raw, err := os.ReadFile(m.stackFile(name))
		if err != nil {
			return reply(404, nil)
		}
		return reply(200, map[string]any{"Name": name, "Yaml": string(raw), "Env": "", "Running": m.running[name]})
	case req.Method == "POST" && path == stackPath, req.Method == "PUT" && strings.HasPrefix(path, stackPath+"/"):
		var body struct{ Name, Yaml string }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return reply(400, nil)
		}
		file := m.stackFile(body.Name)
		if req.Method == "POST" {
			if err := os.Mkdir(filepath.Dir(file), 0o700); err != nil {
				return reply(409, nil)
			}
			// A new stack with the permission mount cannot start there:
			// MOS keeps it stopped.
			m.running[body.Name] = false
		}
		_ = os.Remove(filepath.Join(filepath.Dir(file), "model.json"))
		if err := os.WriteFile(file, []byte(body.Yaml), 0o600); err != nil {
			return reply(500, nil)
		}
		return reply(200, map[string]bool{"ok": true})
	}
	return reply(404, nil)
}

const stackPath = "/docker/mos/compose/stacks"

// composeNode is one server of the Compose fixture.
type composeNode struct {
	testPeer
	mos  *stackMOS
	pool string
}

func (n composeNode) permit(id string) string {
	return filepath.Join(n.pool, ".mos-nodecontrol", "transfers", id+".permit")
}
func (n composeNode) volume(key string) string {
	return filepath.Join(n.pool, "volumes", "compose_app_"+key)
}

// composeHosts gives three linked servers the Compose fixture.
func composeHosts(t *testing.T) (a, b, c composeNode) {
	t.Helper()
	pa, pb, pc := threePaired(t)
	routeAll(pa, pb, pc)
	routeAll(pb, pa, pc)
	routeAll(pc, pa, pb)
	dir := testutil.TempDir(t)
	runtimeDir, err := filepath.Abs(filepath.Join("..", "..", "..", "runtime"))
	must(t, err)
	script := filepath.Join(dir, "compose_plan_wrapper.py")
	must(t, os.WriteFile(script, []byte(composePlanWrapper), 0o600))
	python := filepath.Join(dir, "python3")
	must(t, os.WriteFile(python, []byte("#!/bin/sh\nexec /usr/bin/python3 -B -I '"+script+"' '"+runtimeDir+"'\n"), 0o755))
	old := Python
	Python = python
	t.Cleanup(func() { Python = old })
	nodes := []composeNode{}
	for _, p := range []testPeer{pa, pb, pc} {
		pool := p.s.Config.PoolMountPath()
		m := &stackMOS{appdata: filepath.Join(pool, "appdata"), running: map[string]bool{}}
		must(t, os.Mkdir(m.appdata, 0o700))
		must(t, os.Mkdir(filepath.Join(pool, "volumes"), 0o700))
		mos := inventory.WithTransport("http://127.0.0.1/api/v1", m)
		must(t, mos.Unlock("fixture"))
		p.s.Federation.Inventory, p.s.Write = mos, mos
		n := composeNode{p, m, pool}
		p.s.native = composeRuntime(n)
		composePlanHooks(t, n)
		nodes = append(nodes, n)
	}
	return nodes[0], nodes[1], nodes[2]
}

// composePlanHooks: what the plan reads from the system on n.
func composePlanHooks(t *testing.T, n composeNode) {
	dir := testutil.TempDir(t)
	proc, netdir, cg := filepath.Join(dir, "proc"), filepath.Join(dir, "net"), filepath.Join(dir, "cgroup")
	container := strings.Repeat("a", 64)
	for _, d := range []string{filepath.Join(proc, "net"), filepath.Join(netdir, "lo"), filepath.Join(cg, "docker", container)} {
		must(t, os.MkdirAll(d, 0o700))
	}
	testutil.WriteFile(t, filepath.Join(proc, "meminfo"), "MemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n")
	testutil.WriteFile(t, filepath.Join(proc, "cpuinfo"), "processor : 0\nflags : fpu sse2\n")
	testutil.WriteFile(t, filepath.Join(proc, "net", "tcp"), "header\n")
	testutil.WriteFile(t, filepath.Join(cg, "docker", container, "memory.max"), "max\n")
	testutil.WriteFile(t, filepath.Join(cg, "docker", container, "memory.current"), fmt.Sprint(16<<20)+"\n")
	n.s.plan = &planHooks{cgroup: cg, proc: proc, net: netdir, space: 10 << 30,
		native: func(_ context.Context, args ...string) (string, error) {
			switch {
			case args[0] == "du":
				return "209715200\t" + args[len(args)-1] + "\n209715200\ttotal", nil
			case args[0] == "docker" && args[1] == "ps":
				return container, nil
			case args[0] == "docker" && args[1] == "volume":
				return filepath.Join(n.pool, "volumes", args[len(args)-1]), nil
			}
			return "", errors.New("unexpected command " + args[0])
		},
		inventory: func(context.Context) inventory.Snapshot {
			items := []inventory.Workload{}
			if _, err := os.Stat(n.mos.stackFile("app")); err == nil {
				items = append(items, inventory.Workload{Kind: "compose", Name: "app", State: "running"})
			}
			return inventory.Snapshot{Status: "ok", Items: items}
		},
	}
}

// composeDoc is the part of the plugin's compose.yaml the stand-in reads.
type composeDoc struct {
	Services map[string]struct {
		Image   string `json:"image"`
		Volumes []struct {
			Type, Source, Target string
		} `json:"volumes"`
	} `json:"services"`
	Volumes map[string]any `json:"volumes"`
}

// readTree and writeTree carry plain files of a folder as a map.
func readTree(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			raw, _ := os.ReadFile(path)
			rel, _ := filepath.Rel(root, path)
			out[rel] = string(raw)
		}
		return nil
	})
	return out
}
func writeTree(root string, files map[string]string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	for rel, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// composeRuntime stands in for runtime.py on one server.
func composeRuntime(n composeNode) func(runtimeAdapter, string, migration.Grant, any) error {
	return func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		key := stageKey(g)
		// A preview gets only the pool descriptor. Only the transfer
		// operations below need a staging directory.
		stage := ""
		if r.dir != nil {
			stage = r.dir.Path()
		}
		template, err := os.ReadFile(r.p.Template)
		if err != nil {
			return err
		}
		var doc composeDoc
		if err := json.Unmarshal(template, &doc); err != nil {
			return err
		}
		keys := []string{}
		for k := range doc.Volumes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		stack, _ := os.ReadFile(n.mos.stackFile(r.p.Name))
		n.mos.mu.Lock()
		running := n.mos.running[r.p.Name]
		n.mos.mu.Unlock()
		setRunning := func(v bool) { n.mos.mu.Lock(); n.mos.running[r.p.Name] = v; n.mos.mu.Unlock() }
		permit := n.permit(r.p.ID)
		exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
		switch op {
		case "adopt":
			if !exists(permit) {
				return os.WriteFile(permit, []byte(r.p.ID), 0o400)
			}
		case "source-check":
			if !bytes.Equal(stack, template) || !running {
				return errors.New("MOS working and approved Compose definitions differ")
			}
		case "layout":
			// Images and mounts, bind folders relative to the data folder.
			var parts []string
			for name, svc := range doc.Services {
				for _, v := range svc.Volumes {
					if v.Source == permit {
						continue
					}
					parts = append(parts, name+" "+svc.Image+" "+v.Type+" "+strings.TrimPrefix(v.Source, r.p.Data)+" "+v.Target)
				}
			}
			sort.Strings(parts)
			*out.(*string) = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\n"))))
		case "quarantine":
			if exists(permit) {
				if err := os.Rename(permit, filepath.Join(stage, key+".spent-permit")); err != nil {
					return err
				}
			}
			setRunning(false)
			if exists(r.p.Data) && !exists(filepath.Join(stage, key+".data")) {
				if err := os.Rename(r.p.Data, filepath.Join(stage, key+".data")); err != nil {
					return err
				}
			}
			for _, k := range keys {
				slot := filepath.Join(stage, key+".volume-"+k)
				if exists(n.volume(k)) && !exists(slot) {
					if err := os.Rename(n.volume(k), slot); err != nil {
						return err
					}
					if err := os.Mkdir(n.volume(k), 0o700); err != nil {
						return err
					}
				}
			}
		case "export":
			bundle := map[string]map[string]string{"bind": readTree(filepath.Join(stage, key+".data"))}
			for _, k := range keys {
				bundle["volume-"+k] = readTree(filepath.Join(stage, key+".volume-"+k))
			}
			raw, _ := json.Marshal(bundle)
			return os.WriteFile(filepath.Join(stage, key+".archive"), raw, 0o600)
		case "target-check":
			if exists(permit) || exists(r.p.Data) || !bytes.Equal(stack, template) || running {
				return errors.New("destination requires a registered, gated MOS stack")
			}
			for _, k := range keys {
				if entries, _ := os.ReadDir(n.volume(k)); len(entries) > 0 {
					return errors.New("destination named volume has data or a different owner")
				}
			}
			*out.(*migration.Target) = migration.Target{Architecture: runtime.GOARCH, CPU: []string{}, Memory: 8 << 30, Space: 64 << 30,
				Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"lo"},
				Published: publishedOf(stack)}
		case "prepare":
			raw, err := os.ReadFile(filepath.Join(stage, key+".incoming"))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(stage, key+".inert"), raw, 0o600); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(stage, key+".prepared"), []byte(g.Digest), 0o600)
		case "activate":
			raw, err := os.ReadFile(filepath.Join(stage, key+".inert"))
			if err != nil {
				return err
			}
			var bundle map[string]map[string]string
			if err := json.Unmarshal(raw, &bundle); err != nil {
				return err
			}
			if err := writeTree(r.p.Data, bundle["bind"]); err != nil {
				return err
			}
			for _, k := range keys {
				if err := writeTree(n.volume(k), bundle["volume-"+k]); err != nil {
					return err
				}
			}
			if !exists(permit) {
				if err := os.WriteFile(permit, []byte(r.p.ID), 0o400); err != nil {
					return err
				}
			}
			setRunning(true)
		default:
			return errors.New("unexpected native step " + op)
		}
		return nil
	}
}

// operatorProject sets up the operator's own project "app" on n: its YAML
// in MOS (plain keys), the model docker compose config gives for it, and
// its data. bind is the bind data folder relative to the pool, or "".
func operatorProject(t *testing.T, n composeNode, bind string) {
	t.Helper()
	operatorProjectWithPolicy(t, n, bind, false)
}

func operatorProjectWithPolicy(t *testing.T, n composeNode, bind string, neverPull bool) {
	t.Helper()
	dir := filepath.Dir(n.mos.stackFile("app"))
	must(t, os.Mkdir(dir, 0o700))
	yaml := "services:\n  web:\n    image: " + composeImage + "\n    restart: unless-stopped\n    volumes:\n      - db:/db\n"
	mounts := []map[string]any{{"type": "volume", "source": "db", "target": "/db"}}
	if bind != "" {
		folder := filepath.Join(n.pool, bind, "www")
		must(t, writeTree(folder, map[string]string{"index.html": "bind v1"}))
		yaml += "      - " + folder + ":/www\n"
		mounts = append(mounts, map[string]any{"type": "bind", "source": folder, "target": "/www", "bind": map[string]any{"create_host_path": false}})
	}
	yaml += "volumes:\n  db:\n"
	web := map[string]any{"image": composeImage, "restart": "unless-stopped", "networks": map[string]any{"default": nil}, "volumes": mounts}
	if neverPull {
		yaml = strings.Replace(yaml, "    restart:", "    pull_policy: never\n    restart:", 1)
		web["pull_policy"] = "never"
	}
	model := map[string]any{"name": "compose_app", "networks": map[string]any{"default": map[string]any{"name": "compose_app_default"}},
		"volumes":  map[string]any{"db": map[string]any{"name": "compose_app_db"}},
		"services": map[string]any{"web": web}}
	raw, _ := json.Marshal(model)
	must(t, os.WriteFile(filepath.Join(dir, "model.json"), raw, 0o600))
	must(t, os.WriteFile(n.mos.stackFile("app"), []byte(yaml), 0o600))
	must(t, writeTree(n.volume("db"), map[string]string{"data.txt": "volume v1"}))
	n.mos.running["app"] = true
}

// automaticCompose plans the project's move and runs Automatic with what
// the page sends: the plan's figures and its bind data folder.
func automaticCompose(t *testing.T, from, to composeNode, bind string) (MovePlan, error) {
	t.Helper()
	ctx := context.Background()
	q := Command{Node: from.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: to.id.NodeID, DataRoot: bind}
	p, err := from.s.makePlan(ctx, q)
	must(t, err)
	if !p.Ready {
		return p, fmt.Errorf("plan not ready: blocked %q, ties %+v, checks %+v", p.Blocked, p.Ties, p.Checks)
	}
	q.Operation, q.Memory, q.Archive, q.Expanded, q.DataRoot = "auto-move", *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB, p.BindDirectory
	return p, from.s.autoMove(ctx, q, uuid.NewString(), func(int, string) error { return nil })
}

// composeOwner checks the project may start on owner only, runs there, and
// that every other server's copy is fenced: no permission file, not running.
func composeOwner(t *testing.T, workload string, owner composeNode, all ...composeNode) uint64 {
	t.Helper()
	for _, n := range all {
		mayStart := n.s.ledger().MayStart(workload)
		_, err := os.Lstat(n.permit(workload))
		hasPermit := err == nil
		n.mos.mu.Lock()
		running := n.mos.running["app"]
		n.mos.mu.Unlock()
		want := n.id.NodeID == owner.id.NodeID
		if mayStart != want || hasPermit != want || running != want {
			t.Fatalf("server %s: may start %v, permission file %v, running %v (owner should be %s)", n.id.NodeID, mayStart, hasPermit, running, owner.id.NodeID)
		}
	}
	_, epoch, _, err := owner.s.ledger().Status(workload)
	must(t, err)
	return epoch
}

// The named-volume project: A to B, B to A, A to B. Each step leaves the
// project startable on exactly one server, the volume's data with it, and
// the authority epoch higher than before.
func TestComposeProjectMovesAgain(t *testing.T) {
	a, b, c := composeHosts(t)
	operatorProject(t, a, "")
	workload := composeID(a.id.NodeID, "app")
	last := uint64(0)
	for i, hop := range [][2]composeNode{{a, b}, {b, a}, {a, b}} {
		from, to := hop[0], hop[1]
		if _, err := automaticCompose(t, from, to, ""); err != nil {
			t.Fatalf("move %d: %v", i+1, err)
		}
		epoch := composeOwner(t, workload, to, a, b, c)
		if epoch <= last {
			t.Fatalf("move %d: epoch %d after %d", i+1, epoch, last)
		}
		last = epoch
		if got := readTree(to.volume("db")); got["data.txt"] != "volume v1" {
			t.Fatalf("move %d: volume data %v", i+1, got)
		}
		if got := readTree(from.volume("db")); len(got) != 0 {
			t.Fatalf("move %d: the old owner's volume still holds %v", i+1, got)
		}
	}
}

// The same with one bind folder. The operator names its data folder once,
// on the first server. After that each plan fills it in from the saved
// profile: on the second server the data is in the plugin's own folder for
// the workload, and back on the first it returns to the operator's folder.
func TestComposeProjectWithABindFolderMovesAgain(t *testing.T) {
	a, b, c := composeHosts(t)
	operatorProject(t, a, "apps/app")
	workload := composeID(a.id.NodeID, "app")
	own := filepath.Join(a.pool, "apps", "app")
	plugin := filepath.Join(b.pool, "nodecontrol-apps", workload)
	last := uint64(0)
	for i, hop := range []struct {
		from, to   composeNode
		typed      string // what the operator enters in the Bind data folder field
		shown      string // what the plan fills in
		arrives    string // where the bind data is on the new owner
		leftBehind string
	}{
		{a, b, "apps/app", "apps/app", plugin, own},
		{b, a, "", "", own, plugin},
		{a, b, "", "apps/app", plugin, own},
	} {
		p, err := automaticCompose(t, hop.from, hop.to, hop.typed)
		if err != nil {
			t.Fatalf("move %d: %v", i+1, err)
		}
		if p.BindDirectory != hop.shown {
			t.Fatalf("move %d: the plan's bind data folder %q, want %q", i+1, p.BindDirectory, hop.shown)
		}
		epoch := composeOwner(t, workload, hop.to, a, b, c)
		if epoch <= last {
			t.Fatalf("move %d: epoch %d after %d", i+1, epoch, last)
		}
		last = epoch
		if got := readTree(filepath.Join(hop.arrives, "www")); got["index.html"] != "bind v1" {
			t.Fatalf("move %d: bind data on the new owner: %v", i+1, got)
		}
		if _, err := os.Lstat(hop.leftBehind); err == nil {
			t.Fatalf("move %d: the old owner still has its bind data folder %s", i+1, hop.leftBehind)
		}
		if got := readTree(hop.to.volume("db")); got["data.txt"] != "volume v1" {
			t.Fatalf("move %d: volume data %v", i+1, got)
		}
	}
}

func TestComposeDiscoveredFolderRoundTrip(t *testing.T) {
	t.Run("default", func(t *testing.T) { discoveredFolderRoundTrip(t, "") })
	t.Run("never", func(t *testing.T) { discoveredFolderRoundTrip(t, "never") })
}

func discoveredFolderRoundTrip(t *testing.T, policy string) {
	t.Helper()
	a, b, c := composeHosts(t)
	operatorProjectWithPolicy(t, a, "apps/app", policy == "never")
	workload := composeID(a.id.NodeID, "app")
	sibling := filepath.Join(a.pool, "apps/app/other")
	must(t, writeTree(sibling, map[string]string{"untouched": "local"}))
	for _, hop := range []struct {
		from, to       composeNode
		shown, arrives string
	}{
		{a, b, "apps/app/www", filepath.Join(b.pool, "nodecontrol-apps", workload)},
		{b, a, "", filepath.Join(a.pool, "apps/app/www")},
	} {
		p, err := automaticCompose(t, hop.from, hop.to, "")
		must(t, err)
		composeOwner(t, workload, hop.to, a, b, c)
		raw, err := os.ReadFile(hop.to.mos.stackFile("app"))
		must(t, err)
		var doc struct {
			Services map[string]struct {
				PullPolicy string `json:"pull_policy"`
			} `json:"services"`
		}
		must(t, json.Unmarshal(raw, &doc))
		if doc.Services["web"].PullPolicy != policy {
			t.Fatal("image pull policy changed on transfer")
		}
		if p.BindDirectory != hop.shown || readTree(hop.arrives)["index.html"] != "bind v1" ||
			readTree(hop.to.volume("db"))["data.txt"] != "volume v1" || readTree(sibling)["untouched"] != "local" {
			t.Fatalf("unexpected mapping or data after moving with %q", p.BindDirectory)
		}
	}
}

// What stays refused. The first server takes the project back only when
// its own records prove it moved it away: an unrelated stack of that name
// there, or one that was changed, is refused before anything stops.
func TestComposeMoveBackNeedsTheServersOwnProof(t *testing.T) {
	a, b, c := composeHosts(t)
	operatorProject(t, a, "")
	workload := composeID(a.id.NodeID, "app")
	if _, err := automaticCompose(t, a, b, ""); err != nil {
		t.Fatal(err)
	}
	composeOwner(t, workload, b, a, b, c)
	// The stopped project kept on the first server was changed in MOS.
	file := a.mos.stackFile("app")
	kept, err := os.ReadFile(file)
	must(t, err)
	must(t, os.WriteFile(file, append(kept, ' '), 0o600))
	_, err = automaticCompose(t, b, a, "")
	if err == nil || !strings.Contains(err.Error(), "destination already has an unrelated or running project") || !strings.Contains(err.Error(), "Nothing was moved") {
		t.Fatalf("move back onto a changed stack: %v", err)
	}
	composeOwner(t, workload, b, a, b, c)
	must(t, os.WriteFile(file, kept, 0o600))

	// A third server never had it: it is no former owner, and a stack of
	// that name there is not taken.
	operatorProject(t, c, "")
	c.mos.running["app"] = false
	p, err := automaticCompose(t, b, c, "")
	if err == nil || p.Ready || !checkFailed(p, "The name is free on the destination") {
		t.Fatalf("plan onto another server's own stack of the same name: %v", err)
	}
	// Automatic run without the plan: preparation refuses there.
	q := Command{Node: b.id.NodeID, Operation: "auto-move", Kind: "compose", Name: "app", Destination: c.id.NodeID, Memory: 80, Archive: 264, Expanded: 264}
	err = b.s.autoMove(context.Background(), q, uuid.NewString(), func(int, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "destination already has an unrelated or running project") || !strings.Contains(err.Error(), "Nothing was moved") {
		t.Fatalf("move onto another server's own stack of the same name: %v", err)
	}
	if c.s.ledger().MayStart(workload) || !b.s.ledger().MayStart(workload) {
		t.Fatal("ownership changed")
	}

	// The proof itself: a finished move away from this server, of this
	// workload, with its own saved profile.
	phase, _, grant, err := a.s.ledger().Status(workload)
	must(t, err)
	cp := composePlacement{ID: workload, Name: "app"}
	if !a.s.formerOwner(cp, phase, grant) {
		t.Fatalf("the first server is not its former owner: %s %+v", phase, grant)
	}
	for _, other := range []struct {
		why   string
		p     composePlacement
		phase string
		grant migration.Grant
	}{
		{"another workload", composePlacement{ID: uuid.NewString(), Name: "app"}, phase, grant},
		{"another name", composePlacement{ID: workload, Name: "other"}, phase, grant},
		{"an unfinished move", cp, "relinquished", grant},
		{"still the owner", cp, "owner", grant},
		{"a move it did not send", cp, phase, migration.Grant{Workload: workload, Source: c.id.NodeID}},
	} {
		if a.s.formerOwner(other.p, other.phase, other.grant) {
			t.Fatalf("%s counted as proof", other.why)
		}
	}
	if b.s.formerOwner(cp, "owner", grant) || c.s.formerOwner(cp, "", migration.Grant{}) {
		t.Fatal("the owner or a stranger counted as a former owner")
	}
}

// LR-015 W-5: when the Bind data folder field is the fix, the plan says so,
// not "change the project in MOS".
func TestComposePlanSuggestsOnlyTheMountedFolder(t *testing.T) {
	a, b, _ := composeHosts(t)
	operatorProject(t, a, "apps/app")
	plan := func(bind string) MovePlan {
		p, err := a.s.makePlan(context.Background(), Command{Node: a.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: b.id.NodeID, DataRoot: bind})
		must(t, err)
		return p
	}
	p := plan("")
	if !p.Ready || p.BindDirectory != "apps/app/www" {
		t.Fatalf("expected the exact live mount: %+v", p)
	}
	must(t, os.Mkdir(filepath.Join(a.pool, "other"), 0o700))
	if p := plan("other"); p.Ready || len(p.Ties) != 1 || !strings.Contains(p.Ties[0].What, "not under the bind data folder entered (other)") ||
		!strings.Contains(p.Ties[0].Fix, "Bind data folder field") || !strings.Contains(p.Ties[0].Fix, "moved to this server, leave the field empty") {
		t.Fatalf("a folder that does not hold the bind folders: %+v", p.Ties)
	}
	if p := plan("apps/app"); !p.Ready {
		t.Fatalf("with the folder: %+v %+v", p.Ties, p.Checks)
	}
	must(t, os.RemoveAll(filepath.Join(a.pool, "appdata", "compose_app")))
	operatorProject(t, a, "")
	if p := plan("apps/app"); p.Ready || !strings.Contains(p.Ties[0].Fix, "leave the Bind data folder field empty") {
		t.Fatalf("a folder entered for a named-volume project: %+v", p.Ties)
	}
}

func TestPoolSpaceUnknownIsNotAFailedComparison(t *testing.T) {
	checks := planChecks(nil, planFacts{Space: 10 << 30}, MovePlan{Kind: "compose", Name: "app"})
	space := checks[5]
	if space.OK || !space.Unknown || strings.Contains(space.Detail, "plus") || !strings.Contains(space.Detail, "not known yet") {
		t.Fatalf("unknown size: %+v", space)
	}
	n := uint64(264)
	space = planChecks(nil, planFacts{Space: 10 << 30}, MovePlan{Kind: "compose", Name: "app", ArchiveMiB: &n, ExpandedMiB: &n})[5]
	if !space.OK || space.Unknown || space.Detail != "needs 264 MiB plus 264 MiB, 10240 MiB available" {
		t.Fatalf("known size: %+v", space)
	}
}
