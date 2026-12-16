package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// The plugin's own start command is the second line of defence behind the
// native start gates: a workload that has moved away (fenced) is not started
// by the plugin, and nothing but a stop runs while the server is in
// maintenance. Each test runs the start through Execute, the task worker's
// entry, against a MOS that records every write it is asked for.

// startMOS answers MOS's workload lists and records each write. A container
// runs after a start or restart and stops after a stop. dockerDown makes
// the Docker list unavailable.
type startMOS struct {
	mu         sync.Mutex
	writes     []string
	state      map[string]string
	project    string // the Docker project name of web-app-1
	dockerDown bool
}

func (m *startMOS) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	reply := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	if r.Method == http.MethodPost {
		m.writes = append(m.writes, path)
		parts := strings.Split(path, "/")
		name, verb := parts[len(parts)-2], parts[len(parts)-1]
		m.state[name] = map[string]string{"start": "running", "restart": "running", "stop": "stopped"}[verb]
		return reply(http.StatusNoContent, "")
	}
	switch path {
	case "lxc/containers":
		b, _ := json.Marshal([]map[string]string{{"name": "guest", "state": m.state["guest"]}})
		return reply(http.StatusOK, string(b))
	case "docker/containers/json":
		if m.dockerDown {
			return reply(http.StatusInternalServerError, "")
		}
		b, _ := json.Marshal([]map[string]any{{"Names": []string{"/web-app-1"}, "State": m.state["web-app-1"], "Labels": map[string]string{"com.docker.compose.project": m.project}}})
		return reply(http.StatusOK, string(b))
	case "docker/mos/compose/stacks":
		b, _ := json.Marshal([]map[string]any{{"name": "web", "running": m.state["web"] == "running"}})
		return reply(http.StatusOK, string(b))
	}
	return reply(http.StatusNotFound, "")
}

func (m *startMOS) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.writes)
}

// startHost is one server with a move profile for LXC container guest and
// for Compose project web (whose container is web-app-1), both owned here.
func startHost(t *testing.T) (a testPeer, mos *startMOS, lxcID, composeID string, run func(op, kind, name string) error) {
	t.Helper()
	a, b := newPeer(t, 1), newPeer(t, 2)
	lxcID, composeID = uuid.NewString(), uuid.NewString()
	pool := a.s.Config.PoolMountPath()
	guest := migration.Guest{Architecture: "amd64", RequiredCPU: []string{}, Memory: 100, Archive: 4096, Expanded: 4096, Network: "guestnet", Backing: "directory", Features: []string{}}
	profiles := []Profile{
		{ID: lxcID, Kind: "lxc", Name: "guest", Peers: []string{b.id.NodeID}, Data: filepath.Join(pool, "guest", "rootfs"), Definition: filepath.Join(pool, "guest", "config"), Template: filepath.Join(a.s.Config.StateDir, "templates", "guest"), Guest: guest},
		{ID: composeID, Kind: "compose", Name: "web", Peers: []string{b.id.NodeID}, Data: filepath.Join(pool, "web", "data"), Definition: filepath.Join(pool, "web", "compose"), Template: filepath.Join(a.s.Config.StateDir, "templates", "web"), Guest: guest},
	}
	raw, _ := json.Marshal(profiles)
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "profiles.json"), raw, 0o600))
	must(t, os.Mkdir(a.s.ledger().Dir, 0o700))
	must(t, a.s.ledger().Adopt(lxcID))
	must(t, a.s.ledger().Adopt(composeID))
	mos = &startMOS{project: "web", state: map[string]string{"guest": "stopped", "web-app-1": "stopped", "web": "stopped"}}
	writer := inventory.WithTransport("http://127.0.0.1/api/v1", mos)
	must(t, writer.Unlock("fixture"))
	a.s.Write, a.s.Federation.Inventory = writer, writer
	run = func(op, kind, name string) error {
		payload, _ := json.Marshal(Command{Node: a.id.NodeID, Operation: op, Kind: kind, Name: name})
		return a.s.Execute(context.Background(), tasks.Task{ID: uuid.NewString(), Actor: "administrator"}, string(payload), func(int, string) error { return nil })
	}
	return a, mos, lxcID, composeID, run
}

// fenceTo fences workload on a towards a new owner, as the first step of a
// move does.
func fenceTo(t *testing.T, a testPeer, workload string) {
	t.Helper()
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: uuid.NewString(), Epoch: 2, Digest: strings.Repeat("0", 64)}
	must(t, a.s.ledger().Fence(g, noRuntime{}))
	if a.s.ledger().MayStart(workload) {
		t.Fatal("the fenced workload may still start")
	}
}

// A moved-away LXC container and a moved-away Compose project (and its
// Docker container) are not started or restarted by the plugin: the
// refusal comes before MOS is asked for anything (control.go, the two
// MayStart checks in Execute).
func TestFencedWorkloadIsNotStartedByThePlugin(t *testing.T) {
	a, mos, lxcID, composeID, run := startHost(t)
	workloads := [][2]string{{"lxc", "guest"}, {"compose", "web"}, {"docker", "web-app-1"}}
	// While this server owns them, the same starts go through.
	for _, w := range workloads {
		if err := run("start", w[0], w[1]); err != nil {
			t.Fatalf("start %s %s on its owner: %v", w[0], w[1], err)
		}
	}
	want := []string{"lxc/containers/guest/start", "docker/mos/compose/stacks/web/start", "docker/containers/web-app-1/start"}
	if got := mos.sent(); !slices.Equal(got, want) {
		t.Fatalf("writes on the owner: %v", got)
	}
	fenceTo(t, a, lxcID)
	fenceTo(t, a, composeID)
	for _, op := range []string{"start", "restart"} {
		for _, w := range workloads {
			if err := run(op, w[0], w[1]); !errors.Is(err, migration.ErrAuthority) || !strings.Contains(err.Error(), " may not start on this server") {
				t.Errorf("%s %s %s after it moved away: %v", op, w[0], w[1], err)
			}
		}
	}
	if got := mos.sent(); !slices.Equal(got, want) {
		t.Fatalf("MOS was asked to act on a moved-away workload: %v", got)
	}
}

// Only the Compose project is fenced: its Docker container is still refused
// by its project's record, and the owned LXC container still starts.
func TestFencedComposeProjectRefusesItsDockerContainer(t *testing.T) {
	a, mos, _, composeID, run := startHost(t)
	fenceTo(t, a, composeID)
	if err := run("start", "docker", "web-app-1"); !errors.Is(err, migration.ErrAuthority) || !strings.Contains(err.Error(), "may not start on this server") {
		t.Fatalf("start of a container of a moved-away project: %v", err)
	}
	if err := run("start", "lxc", "guest"); err != nil {
		t.Fatalf("start of the owned container: %v", err)
	}
	if got := mos.sent(); !slices.Equal(got, []string{"lxc/containers/guest/start"}) {
		t.Fatalf("writes: %v", got)
	}
	// A container that MOS's boot autostart made carries no MOS labels, only
	// Docker's project name, which MOS writes as compose_<name>: it is still
	// its project's container.
	mos.mu.Lock()
	mos.project = "compose_web"
	mos.mu.Unlock()
	if err := run("start", "docker", "web-app-1"); !errors.Is(err, migration.ErrAuthority) || !strings.Contains(err.Error(), "compose/web may not start on this server") {
		t.Fatalf("start of a container that carries only Docker's project name: %v", err)
	}
	// Without a full workload list the plugin cannot tell which project a
	// Docker container belongs to, and does not start it.
	mos.mu.Lock()
	mos.dockerDown = true
	mos.mu.Unlock()
	if err := run("start", "docker", "other-app"); err == nil || !strings.Contains(err.Error(), "could not read its full workload list from MOS") || !strings.Contains(err.Error(), "Nothing was started") {
		t.Fatalf("Docker start without the workload list: %v", err)
	}
	if got := mos.sent(); len(got) != 1 {
		t.Fatalf("writes: %v", got)
	}
}

// In maintenance the plugin starts and restarts nothing, even a workload it
// owns; a stop still goes through. After maintenance the start does.
func TestMaintenanceRefusesStartAndRestart(t *testing.T) {
	a, mos, _, _, run := startHost(t)
	must(t, a.s.setMaintenance(true))
	for _, op := range []string{"start", "restart"} {
		for _, w := range [][2]string{{"lxc", "guest"}, {"compose", "web"}, {"docker", "web-app-1"}} {
			if err := run(op, w[0], w[1]); err == nil || !strings.Contains(err.Error(), "this server is in maintenance") {
				t.Errorf("%s %s %s in maintenance: %v", op, w[0], w[1], err)
			}
		}
	}
	if got := mos.sent(); len(got) != 0 {
		t.Fatalf("MOS was asked to start in maintenance: %v", got)
	}
	if err := run("stop", "lxc", "guest"); err != nil {
		t.Fatalf("stop in maintenance: %v", err)
	}
	must(t, a.s.setMaintenance(false))
	if err := run("start", "lxc", "guest"); err != nil {
		t.Fatalf("start after maintenance: %v", err)
	}
	if got := mos.sent(); !slices.Equal(got, []string{"lxc/containers/guest/stop", "lxc/containers/guest/start"}) {
		t.Fatalf("writes: %v", got)
	}
}
