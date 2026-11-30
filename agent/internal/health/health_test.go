package health

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

// fixture returns a config whose MOS release and mountinfo files live in a
// temp dir, plus helpers to rewrite them.
func fixture(t *testing.T) (*config.Config, func(release, mountinfo string)) {
	t.Helper()
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.MOSReleasePath = filepath.Join(dir, "mos-release.json")
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	cfg.PoolsRoot = "/mnt"
	set := func(release, mountinfo string) {
		if release != "" {
			testutil.WriteFile(t, cfg.MOSReleasePath, release)
		}
		testutil.WriteFile(t, cfg.MountInfoPath, mountinfo)
	}
	set(`{"mos":{"version":"0.6.3","channel":"stable"}}`, "28 1 0:25 / / rw - rootfs rootfs rw\n")
	return cfg, set
}

func someIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	id, _, err := identity.LoadOrCreate(filepath.Join(testutil.TempDir(t), "state"))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStatusTransitions(t *testing.T) {
	cfg, set := fixture(t)
	c := NewCollector(cfg, time.Now())

	if r := c.Report(); r.Status != StatusStarting || r.Identity.State != "pending" || r.NodeID != nil {
		t.Fatalf("before identity: %+v", r)
	}

	c.SetIdentityError(os.ErrPermission)
	if r := c.Report(); r.Status != StatusDegraded || r.Identity.State != "error" || r.Identity.Error == "" {
		t.Fatalf("identity error: %+v", r)
	}

	id := someIdentity(t)
	c.SetIdentity(id)
	r := c.Report()
	if r.Status != StatusOK || r.NodeID == nil || *r.NodeID != id.NodeID || r.PublicKeyFingerprint == nil {
		t.Fatalf("healthy: %+v", r)
	}
	if r.PluginVersion != version.Version {
		t.Fatalf("plugin version %q", r.PluginVersion)
	}
	if r.MOSVersion == nil || *r.MOSVersion != "0.6.3-stable" || r.MOSCompatible == nil || !*r.MOSCompatible {
		t.Fatalf("MOS fields: %+v", r)
	}
	if r.Pool.State != "unconfigured" || r.Pool.Name != nil {
		t.Fatalf("pool: %+v", r.Pool)
	}

	// An unsupported MOS version degrades the report.
	set(`{"mos":{"version":"0.9.0","channel":"stable"}}`, "")
	if r := c.Report(); r.Status != StatusDegraded || r.MOSCompatible == nil || *r.MOSCompatible {
		t.Fatalf("unsupported MOS: %+v", r)
	}
}

func TestMOSVersionUnknownIsNullNotFatal(t *testing.T) {
	cfg, _ := fixture(t)
	if err := os.Remove(cfg.MOSReleasePath); err != nil {
		t.Fatal(err)
	}
	c := NewCollector(cfg, time.Now())
	c.SetIdentity(someIdentity(t))
	r := c.Report()
	if r.MOSVersion != nil || r.MOSCompatible != nil {
		t.Fatalf("expected null MOS fields: %+v", r)
	}
	if r.Status != StatusOK || !hasWarning(r, "MOS version unknown") {
		t.Fatalf("status %q warnings %v", r.Status, r.Warnings)
	}
}

func TestPoolStatus(t *testing.T) {
	cfg, set := fixture(t)
	cfg.LogPool = "tank"
	c := NewCollector(cfg, time.Now())
	c.SetIdentity(someIdentity(t))

	r := c.Report()
	if r.Pool.State != "not_mounted" || r.Pool.Name == nil || *r.Pool.Name != "tank" || r.Status != StatusDegraded {
		t.Fatalf("not mounted: %+v status %s", r.Pool, r.Status)
	}

	set("", "28 1 0:25 / / rw - rootfs rootfs rw\n91 28 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n")
	r = c.Report()
	if r.Pool.State != "mounted" || r.Status != StatusOK {
		t.Fatalf("mounted: %+v status %s", r.Pool, r.Status)
	}

	if err := os.Remove(cfg.MountInfoPath); err != nil {
		t.Fatal(err)
	}
	if r = c.Report(); r.Pool.State != "unknown" {
		t.Fatalf("unreadable mountinfo should be 'unknown', got %+v", r.Pool)
	}
}

func TestWarningsAreDeduplicatedAndNeverNil(t *testing.T) {
	cfg, _ := fixture(t)
	c := NewCollector(cfg, time.Now())
	c.AddWarning("x")
	c.AddWarning("x")
	r := c.Report()
	n := 0
	for _, w := range r.Warnings {
		if w == "x" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("warning repeated %d times", n)
	}
	raw, _ := json.Marshal(NewCollector(cfg, time.Now()).Report())
	if strings.Contains(string(raw), `"warnings":null`) {
		t.Fatal("warnings must serialise as an array")
	}
}

func TestServerAndQuery(t *testing.T) {
	cfg, _ := fixture(t)
	c := NewCollector(cfg, time.Now())
	id := someIdentity(t)
	c.SetIdentity(id)

	sock := filepath.Join(testutil.RunDir(t), "agent.sock")
	srv, err := Listen(sock, c.Report)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()

	st, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %o, want 600", st.Mode().Perm())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := Query(ctx, sock)
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	if r.NodeID == nil || *r.NodeID != id.NodeID || r.Status != StatusOK {
		t.Fatalf("report over socket: %+v", r)
	}

	// Other paths and methods are refused.
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}}
	for path, want := range map[string]int{"/": 404, "/health/x": 404, "/secrets": 404} {
		resp, err := client.Get("http://x" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
	resp, err := client.Post("http://x/health", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /health = %d, want 405", resp.StatusCode)
	}

	shutdownCtx, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve returned %v", err)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatal("socket file not removed on shutdown")
	}
}

func TestListenReplacesStaleSocketButNotOtherFiles(t *testing.T) {
	cfg, _ := fixture(t)
	c := NewCollector(cfg, time.Now())
	run := testutil.RunDir(t)

	// A stale socket: bind then abandon without unlinking.
	stale := filepath.Join(run, "agent.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()

	srv, err := Listen(stale, c.Report)
	if err != nil {
		t.Fatalf("stale socket should be replaced: %v", err)
	}
	_ = srv.Shutdown(context.Background())

	regular := filepath.Join(run, "not-a-socket")
	testutil.WriteFile(t, regular, "keep me")
	if _, err := Listen(regular, c.Report); err == nil {
		t.Fatal("Listen must refuse to replace a regular file")
	}
	if b, _ := os.ReadFile(regular); string(b) != "keep me" {
		t.Fatal("regular file was modified")
	}
}

func TestQueryNoAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := Query(ctx, filepath.Join(testutil.RunDir(t), "agent.sock")); err == nil {
		t.Fatal("expected an error when nothing listens")
	}
}

func hasWarning(r Report, sub string) bool {
	for _, w := range r.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}
