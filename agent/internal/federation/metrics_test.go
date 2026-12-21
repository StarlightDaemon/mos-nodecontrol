package federation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// meter gives a node a sampler that reads a fixture /proc tree. Each call to
// tick writes new counters and takes one sample.
type meter struct {
	t       *testing.T
	root    string
	sampler *metrics.Sampler
	busy    uint64
	now     time.Time
}

func newMeter(t *testing.T) *meter {
	m := &meter{t: t, root: testutil.TempDir(t), now: time.Now().Add(-time.Hour)}
	testutil.WriteFile(t, filepath.Join(m.root, "proc/loadavg"), "0.10 0.20 0.30 1/100 5\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/meminfo"), "MemTotal: 8000000 kB\nMemAvailable: 6000000 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/uptime"), "5000.00 1.00\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/sys/kernel/osrelease"), "6.12.0-test\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/cpuinfo"), "processor\t: 0\nmodel name\t: Example CPU\nphysical id\t: 0\ncore id\t\t: 0\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/self/mountinfo"), "40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw\n")
	testutil.WriteFile(t, filepath.Join(m.root, "proc/net/dev"), "h\nh\n  eth0: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n")
	testutil.WriteFile(t, filepath.Join(m.root, "sys/class/net/eth0/device/vendor"), "0\n")
	testutil.WriteFile(t, filepath.Join(m.root, "sys/block/sda/size"), "2000000\n")
	m.restart()
	return m
}

// restart replaces the sampler, as an agent restart does: history is gone.
func (m *meter) restart() {
	m.now = m.now.Add(time.Minute)
	m.sampler = metrics.New(metrics.Options{Root: m.root, Now: func() time.Time { return m.now }, Primary: func() string { return "eth0" },
		Statfs: func(string) (uint64, uint64, error) { return 4000, 1000, nil }})
	m.stat()
	m.sampler.Refresh()
	m.sampler.Sample() // first reading
	m.tick(2)
}

func (m *meter) stat() {
	testutil.WriteFile(m.t, filepath.Join(m.root, "proc/stat"), fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0\ncpu0 %d 0 0 %d 0 0 0 0\n", m.busy, 100000-m.busy, m.busy, 100000-m.busy))
}

func (m *meter) tick(n int) {
	for i := 0; i < n; i++ {
		m.busy += 25
		m.now = m.now.Add(10 * time.Second)
		m.stat()
		m.sampler.Sample()
	}
}

// metered gives every node a sampler and makes the caches immediate.
func metered(t *testing.T, nodes ...*lanNode) map[*lanNode]*meter {
	out := map[*lanNode]*meter{}
	for _, n := range nodes {
		out[n] = newMeter(t)
		n.stop()
		n.build()
		n.view.Metrics = out[n].sampler
		n.start()
	}
	return out
}

// start is wrapped so every test overview answers at once.
func quick(nodes ...*lanNode) {
	for _, n := range nodes {
		n.view.mc.fresh, n.view.mc.retry, n.view.mc.legacy = time.Nanosecond, time.Nanosecond, time.Nanosecond
	}
}

// mesh starts servers and pairs every one with every other.
func mesh(t *testing.T, l *fakeLAN, names ...string) []*lanNode {
	t.Helper()
	var nodes []*lanNode
	for i, name := range names {
		n := newLANNode(t, l, name, byte(5+i)).start()
		for _, other := range nodes {
			if linked(n, other) {
				continue
			}
			pair(t, other, n)
			// A member introduces the newcomer to the rest; give that a moment.
			for wait := 0; wait < 200 && !all(nodes, func(o *lanNode) bool { return linked(n, o) }); wait++ {
				time.Sleep(5 * time.Millisecond)
			}
		}
		nodes = append(nodes, n)
	}
	// Detailed metrics are an explicit inbound decision on every node.
	allowInventory(t, nodes...)
	return nodes
}

func allowInventory(t *testing.T, nodes ...*lanNode) {
	t.Helper()
	for _, n := range nodes {
		rows, err := ReviewAccess(n.dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range rows {
			a.Allow.Inventory = true
			if err := SetAccess(n.dir, a); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func all(nodes []*lanNode, ok func(*lanNode) bool) bool {
	for _, n := range nodes {
		if !ok(n) {
			return false
		}
	}
	return true
}

// serveFake answers on n's address with n's key and any handler: a paired
// server that misbehaves.
func serveFake(t *testing.T, l *fakeLAN, n *lanNode, h http.HandlerFunc) {
	t.Helper()
	c, err := NewTLS(n.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ln := l.listen(n.endpoint) // before returning, so the first request finds it
	go func() { done <- serve(ctx, ln, c, h) }()
	t.Cleanup(func() { cancel(); <-done })
}

func rowFor(t *testing.T, c ClusterMetrics, n *lanNode) ClusterNode {
	t.Helper()
	for _, row := range c.Nodes {
		if row.NodeID == n.id.NodeID {
			return row
		}
	}
	t.Fatalf("no row for %s in %d nodes", n.name, len(c.Nodes))
	return ClusterNode{}
}

func clusterOf(n *lanNode, res, cursor string) ClusterMetrics {
	if n.view.mc.retry == 0 {
		quick(n)
	}
	time.Sleep(time.Millisecond) // past the (shortened) freshness window
	return n.view.Cluster(context.Background(), res, cursor, "", false)
}

func TestEveryNodeSeesEveryNodesMetrics(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b", "nas-c")
	meters := metered(t, nodes...)
	for _, from := range nodes {
		c := clusterOf(from, metrics.Fine, "")
		if len(c.Nodes) != 3 || !c.Ready || c.Res != metrics.Fine || c.Cursor == "" {
			t.Fatalf("%s sees %d nodes: %+v", from.name, len(c.Nodes), c)
		}
		if !c.Nodes[0].Local || c.Nodes[0].NodeID != from.id.NodeID {
			t.Fatal("this server comes first")
		}
		for _, n := range nodes {
			row := rowFor(t, c, n)
			if !row.Reachable || row.Legacy || row.Hostname != n.name || row.LastSeen == 0 || row.Epoch != meters[n].sampler.Epoch() {
				t.Fatalf("%s row for %s: %+v", from.name, n.name, row)
			}
			if row.Static == nil || row.Static.CPUModel != "Example CPU" || row.Static.Threads != 1 || len(row.Static.Disks) != 1 || row.Static.Disks[0].Name != "sda" {
				t.Fatalf("static: %+v", row.Static)
			}
			if row.Current == nil || row.Current.MemoryTotal != 8000000*1024 || len(row.Current.Pools) != 1 || row.Current.Pools[0].Name != "tank" || len(row.Current.PerCore) != 1 {
				t.Fatalf("current: %+v", row.Current)
			}
			if row.Series == nil || !row.Series.Full || row.Series.Len() != 2 || row.Series.First != 1 || len(row.Series.Cols["cpu"]) != 2 {
				t.Fatalf("series: %+v", row.Series)
			}
		}
	}
}

func TestClusterMetricsDeltas(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b", "nas-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	meters := metered(t, nodes...)
	first := clusterOf(a, metrics.Fine, "")
	meters[b].tick(3)
	meters[a].tick(1)
	second := clusterOf(a, metrics.Fine, first.Cursor)
	for n, want := range map[*lanNode]int{a: 1, b: 3, c: 0} {
		s := rowFor(t, second, n).Series
		if s == nil || s.Full || s.Len() != want || s.First != 3 {
			t.Fatalf("%s delta = %+v, want %d new points from sequence 3", n.name, s, want)
		}
	}
	if rowFor(t, second, b).Current.Time != meters[b].now.Unix() {
		t.Fatal("the current sample follows the peer")
	}
	// The same cursor again gives the same delta; a newer one gives nothing new.
	if s := rowFor(t, clusterOf(a, metrics.Fine, first.Cursor), b).Series; s.Len() != 3 || s.Full {
		t.Fatalf("repeat: %+v", s)
	}
	if s := rowFor(t, clusterOf(a, metrics.Fine, second.Cursor), b).Series; s.Len() != 0 || s.Full {
		t.Fatalf("up to date: %+v", s)
	}
	// An answer with nothing new still carries an empty list of times, never
	// null: the page appends whatever it is given.
	for _, n := range []*lanNode{a, b, c} {
		raw, err := json.Marshal(rowFor(t, clusterOf(a, metrics.Fine, second.Cursor), n).Series)
		if err != nil || !strings.Contains(string(raw), `"t":[]`) || strings.Contains(string(raw), "null") {
			t.Fatalf("%s up to date encodes as %s (%v)", n.name, raw, err)
		}
	}
	// A page that lost its cursor, or sends rubbish, gets everything.
	for _, cursor := range []string{"", "not-a-cursor", "e30"} {
		if s := rowFor(t, clusterOf(a, metrics.Fine, cursor), b).Series; !s.Full || s.Len() != 5 {
			t.Fatalf("cursor %q: %+v", cursor, s)
		}
	}
	// The 24-hour ring is separate: six samples make its first point.
	if s := rowFor(t, clusterOf(a, metrics.Coarse, ""), b).Series; s == nil || s.Res != metrics.Coarse || s.Len() != 0 {
		t.Fatalf("coarse before a minute: %+v", s)
	}
	meters[b].tick(1)
	coarse := clusterOf(a, metrics.Coarse, "")
	if s := rowFor(t, coarse, b).Series; s.Len() != 1 || s.Step != 60 || len(s.Cols["cpu_max"]) != 1 {
		t.Fatalf("coarse: %+v", s)
	}
	meters[b].tick(6)
	if s := rowFor(t, clusterOf(a, metrics.Coarse, coarse.Cursor), b).Series; s.Full || s.Len() != 1 || s.First != 2 {
		t.Fatalf("coarse delta: %+v", s)
	}
	// One node only, and the widget's history-free form.
	one := a.view.Cluster(context.Background(), metrics.Fine, "", b.id.NodeID, false)
	if len(one.Nodes) != 1 || one.Nodes[0].NodeID != b.id.NodeID || one.Nodes[0].Series == nil {
		t.Fatalf("one node: %+v", one.Nodes)
	}
	now := a.view.Cluster(context.Background(), metrics.Fine, "", "", true)
	for _, row := range now.Nodes {
		if row.Series != nil || row.Current == nil {
			t.Fatalf("current only: %+v", row)
		}
	}
}

func TestRestrictedPeerIsHealthyAndLosesCachedDetails(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a, b)
	quick(a, b)
	check := func(restricted bool) {
		t.Helper()
		row := rowFor(t, clusterOf(a, metrics.Fine, ""), b)
		if !row.Reachable || row.Legacy || row.Restricted != restricted || row.Hostname != "nas-b" {
			t.Fatal("wrong restricted peer state")
		}
		if restricted {
			if row.Static != nil || row.Current != nil || row.Resources != nil || row.Pool != nil || row.Series != nil || row.Epoch != "" {
				t.Fatal("stale inventory retained after explicit denial")
			}
		} else if row.Current == nil || row.Static == nil || row.Series == nil {
			t.Fatal("granted metrics unavailable")
		}
	}
	check(false)
	for _, grant := range []bool{false, true} {
		aRow, err := AccessFor(b.dir, a.id.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		aRow.Allow = Permissions{Inventory: grant}
		if err = SetAccess(b.dir, aRow); err != nil {
			t.Fatal(err)
		}
		check(!grant)
	}
}

func TestStaleRestartedAndOldPeers(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b", "nas-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	meters := metered(t, a, b)
	// nas-c runs a version from before /v1/metrics.
	first := clusterOf(a, metrics.Fine, "")
	old := rowFor(t, first, c)
	if !old.Reachable || !old.Legacy || old.Hostname != "nas-c" || old.Series != nil || old.Current != nil || old.Resources == nil || old.PluginVersion != "0.9.9" {
		t.Fatalf("old peer: %+v", old)
	}

	// nas-b goes away: its last data stays, marked with when it was seen.
	seen := rowFor(t, first, b).LastSeen
	b.stop()
	down := clusterOf(a, metrics.Fine, first.Cursor)
	stale := rowFor(t, down, b)
	if stale.Reachable || stale.LastSeen != seen || stale.Current == nil || stale.Hostname != "nas-b" || stale.Static == nil {
		t.Fatalf("stale peer: %+v", stale)
	}
	if !rowFor(t, down, a).Reachable || !rowFor(t, down, c).Reachable {
		t.Fatal("the others keep working")
	}
	// A page opened now still gets the history collected before.
	if s := rowFor(t, clusterOf(a, metrics.Fine, ""), b).Series; s == nil || s.Len() != 2 {
		t.Fatalf("stale history: %+v", s)
	}
	// While a peer is down it is not asked on every poll.
	clusterOf(a, metrics.Fine, "")
	a.view.mc.retry = time.Hour
	clusterOf(a, metrics.Fine, "")
	dials := l.dials.Load()
	clusterOf(a, metrics.Fine, "")
	if got := l.dials.Load() - dials; got != 2 {
		t.Fatalf("%d connections while nas-b backs off; only nas-c should be asked (its metrics route, then its old route)", got)
	}
	a.view.mc.retry = time.Nanosecond
	a.view.mc.mu.Lock()
	a.view.mc.peers[b.id.Fingerprint].retryAt = time.Time{} // the wait is over
	a.view.mc.mu.Unlock()

	// It comes back after a restart: new history, and a page holding an old
	// cursor gets the whole new ring, not a delta that does not fit.
	meters[b].restart()
	meters[b].tick(1)
	b.build()
	b.view.Metrics = meters[b].sampler
	b.start()
	time.Sleep(2 * time.Millisecond)
	back := rowFor(t, clusterOf(a, metrics.Fine, down.Cursor), b)
	if !back.Reachable || back.Series == nil || !back.Series.Full || back.Series.Len() != 3 || back.Series.First != 1 || back.Epoch != meters[b].sampler.Epoch() || back.LastSeen < seen {
		t.Fatalf("after restart: %+v series %+v", back, back.Series)
	}

	// nas-c is updated: the next look finds its metrics.
	mc := newMeter(t)
	c.stop()
	c.build()
	c.view.Metrics = mc.sampler
	c.start()
	updated := rowFor(t, clusterOf(a, metrics.Fine, ""), c)
	if updated.Legacy || updated.Resources != nil || updated.Series == nil || updated.Series.Len() != 2 || updated.Current == nil {
		t.Fatalf("after update: %+v", updated)
	}

	// A removed peer leaves the answer and the cache.
	if err := Revoke(a.dir, c.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if got := clusterOf(a, metrics.Fine, ""); len(got.Nodes) != 2 || len(a.view.mc.peers) != 1 {
		t.Fatalf("after removal: %d nodes, %d cached", len(got.Nodes), len(a.view.mc.peers))
	}
}

func TestMetricsRouteNeedsEnrollment(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a, b)
	stranger := newLANNode(t, l, "nas-x", 9).start()
	for _, path := range []string{"/v1/metrics", "/v1/metrics?res=coarse", "/v1/metrics?static=1&since=0"} {
		if status, body := rawCall(t, stranger, a, http.MethodGet, path, nil); status != http.StatusForbidden || strings.Contains(string(body), "cpu") {
			t.Fatalf("%s for a server that is not paired: %d %s", path, status, body)
		}
	}
	// An enrolled peer is answered, and bad parameters are refused.
	if status, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics", nil); status != http.StatusOK || !strings.Contains(string(body), `"cpu"`) {
		t.Fatalf("enrolled: %d %s", status, body)
	}
	for _, path := range []string{"/v1/metrics?res=hourly", "/v1/metrics?since=-1", "/v1/metrics?since=abc"} {
		if status, _ := rawCall(t, b, a, http.MethodGet, path, nil); status != http.StatusBadRequest {
			t.Fatalf("%s: %d", path, status)
		}
	}
	if status, _ := rawCall(t, b, a, http.MethodPost, "/v1/metrics", nil); status == http.StatusOK {
		t.Fatal("the route is read-only")
	}
	// A different epoch means the asker saw an earlier run: everything comes back.
	_, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics?since=2&epoch=earlier&static=0", nil)
	var n NodeMetrics
	if err := json.Unmarshal(body, &n); err != nil || n.Series == nil || !n.Series.Full || n.Series.Len() != 2 || n.Static != nil {
		t.Fatalf("epoch change: %s", body)
	}
	_, body = rawCall(t, b, a, http.MethodGet, "/v1/metrics?since=1&epoch="+n.Epoch, nil)
	n = NodeMetrics{}
	if err := json.Unmarshal(body, &n); err != nil || n.Series.Full || n.Series.Len() != 1 || n.Static == nil {
		t.Fatalf("delta: %s", body)
	}
}

// What one server tells another, and what the page receives, never holds an
// address, an interface name, a path or error text.
func TestMetricsCarryNoAddressesNamesOrPaths(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b", "nas-c")
	a, b, c := nodes[0], nodes[1], nodes[2]
	metered(t, a, b)
	c.stop() // one unreachable peer, so failure text would show if it leaked
	_, wire := rawCall(t, b, a, http.MethodGet, "/v1/metrics", nil)
	page, err := json.Marshal(clusterOf(a, metrics.Fine, ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{"peer answer": string(wire), "page answer": string(page)} {
		for what, re := range map[string]string{
			"a path":            `/`,
			"an IPv4 address":   `\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`,
			"a port":            `:9443`,
			"an interface name": `eth0|"lo"|docker|veth`,
			"a mount path":      `mnt`,
			"an endpoint field": `endpoint|fingerprint|address`,
			"error text":        `(?i)refused|error|timeout|failed`,
		} {
			if found := regexp.MustCompile(re).FindString(raw); found != "" {
				t.Fatalf("%s contains %s (%q): %s", name, what, found, raw)
			}
		}
		for _, want := range []string{`"hostname":"nas-a"`, `"name":"tank"`, `"cpu_model":"Example CPU"`} {
			if !strings.Contains(raw, want) {
				t.Fatalf("%s lacks %s: %s", name, want, raw)
			}
		}
	}
}

// A paired server that answers with oversized or odd values cannot push
// them into the cache.
func TestPeerMetricsAreScrubbed(t *testing.T) {
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a)
	answer := NodeMetrics{NodeID: b.id.NodeID, Hostname: "<script>", Status: "ok</b>", PluginVersion: "9.9.9", Epoch: "e1",
		Static:  &metrics.Static{CPUModel: "evil/../cpu", Threads: 1 << 40, Disks: []metrics.Disk{{Name: "../../sda", Kind: "x", Model: "<img>"}}},
		Current: &metrics.Current{Pools: []metrics.Pool{{Name: "/mnt/secret"}}, PerCore: make([]float32, 5000)},
		Series:  &metrics.Series{Res: metrics.Fine, First: 1, T: []int64{1}, Cols: map[string]metrics.Column{"cpu": {1}, "surprise": {1}}}}
	b.stop()
	serveFake(t, l, b, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(answer) })
	row := rowFor(t, clusterOf(a, metrics.Fine, ""), b)
	if !row.Reachable || row.Hostname != "" || row.Status != "okb" || row.Static.CPUModel != "evil..cpu" || row.Static.Threads != 4096 || row.Static.Disks[0].Name != "....sda" ||
		row.Static.Disks[0].Kind != "" || row.Static.Disks[0].Model != "img" || row.Current.Pools[0].Name != "mntsecret" || len(row.Current.PerCore) != 1024 || len(row.Series.Cols) != 1 {
		t.Fatalf("not scrubbed: %+v static %+v pools %+v", row.NodeMetrics.Hostname, row.Static, row.Current.Pools)
	}
	// Malformed history, or an answer for another node, is refused outright.
	answer.Series.Cols["cpu"] = metrics.Column{1, 2}
	if row := rowFor(t, clusterOf(a, metrics.Fine, ""), b); row.Reachable {
		t.Fatal("ragged history accepted")
	}
	answer.Series, answer.NodeID = nil, a.id.NodeID
	if row := rowFor(t, clusterOf(a, metrics.Fine, ""), b); row.Reachable {
		t.Fatal("answer for another node accepted")
	}
}

func TestLocalMetricsRoutes(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a, b)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics/{scope}", a.view.ServeMetrics)
	mux.HandleFunc("GET /metrics/{scope}/{id}", a.view.ServeMetrics)
	get := func(path string) (int, []byte) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.Bytes()
	}
	status, body := get("/metrics/local")
	var local NodeMetrics
	if err := json.Unmarshal(body, &local); status != 200 || err != nil || local.NodeID != a.id.NodeID || local.Series == nil || local.Series.Len() != 2 || local.Static == nil || local.Current == nil {
		t.Fatalf("local: %d %s", status, body)
	}
	status, body = get("/metrics/cluster?current=1")
	var all ClusterMetrics
	if err := json.Unmarshal(body, &all); status != 200 || err != nil || len(all.Nodes) != 2 || all.Nodes[1].Series != nil {
		t.Fatalf("cluster: %d %s", status, body)
	}
	status, body = get("/metrics/node/" + b.id.NodeID + "?res=coarse")
	if err := json.Unmarshal(body, &all); status != 200 || err != nil || len(all.Nodes) != 1 || all.Res != metrics.Coarse || all.Nodes[0].Hostname != "nas-b" {
		t.Fatalf("node: %d %s", status, body)
	}
	for _, path := range []string{"/metrics/cluster?res=hourly", "/metrics/elsewhere", "/metrics/node"} {
		if status, _ := get(path); status == 200 {
			t.Fatal("accepted", path)
		}
	}
	// Before setup there is no identity: this server alone, not ready.
	fresh := NewOverview(testutil.TempDir(t), func() health.Report { return health.Report{Hostname: "nas-new", Status: "starting"} })
	fresh.Metrics = newMeter(t).sampler
	got := fresh.Cluster(context.Background(), metrics.Fine, "", "", false)
	if got.Ready || len(got.Nodes) != 1 || !got.Nodes[0].Local || got.Nodes[0].Current == nil || got.Nodes[0].Series.Len() != 2 {
		t.Fatalf("before setup: %+v", got)
	}
	if again := fresh.Cluster(context.Background(), metrics.Fine, got.Cursor, "", false); again.Nodes[0].Series.Len() != 0 || again.Nodes[0].Series.Full {
		t.Fatalf("delta before setup: %+v", again.Nodes[0].Series)
	}
}
