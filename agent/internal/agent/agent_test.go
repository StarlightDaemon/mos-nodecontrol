package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const rootOnlyMountinfo = "28 1 0:25 / / rw - rootfs rootfs rw\n"

// testConfig returns a configuration confined to a temp dir.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.RunDir = filepath.Join(dir, "r")
	cfg.FallbackLogDir = filepath.Join(dir, "log")
	cfg.MOSReleasePath = filepath.Join(dir, "mos-release.json")
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	cfg.PoolsRoot = filepath.Join(dir, "mnt")
	testutil.WriteFile(t, cfg.MOSReleasePath, `{"mos":{"version":"0.6.3","channel":"stable"}}`)
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo)
	if n := len(cfg.SocketPath()); n > 100 {
		t.Fatalf("socket path too long (%d): set NC_TEST_TMP to a shorter directory", n)
	}
	return cfg
}

type running struct {
	cancel context.CancelFunc
	done   chan error
}

func start(t *testing.T, cfg *config.Config, opts Options) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- Run(ctx, cfg, opts) }()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

func (r *running) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		r.done <- err // keep Cleanup from blocking
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not stop")
		return nil
	}
}

func query(t *testing.T, cfg *config.Config) (health.Report, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := health.Query(ctx, cfg.SocketPath())
	if err != nil {
		return health.Report{}, err
	}
	var rep health.Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	return rep, nil
}

// waitFor polls until cond is true or fails the test.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitHealthy(t *testing.T, cfg *config.Config) health.Report {
	t.Helper()
	var rep health.Report
	waitFor(t, "status ok", func() bool {
		r, err := query(t, cfg)
		rep = r
		return err == nil && r.Status == health.StatusOK
	})
	return rep
}

func TestRunServesHealthAndShutsDownCleanly(t *testing.T) {
	cfg := testConfig(t)
	r := start(t, cfg, Options{})
	rep := waitHealthy(t, cfg)

	if rep.NodeID == nil || rep.Identity.State != "ok" {
		t.Fatalf("report: %+v", rep)
	}
	if rep.MOSVersion == nil || *rep.MOSVersion != "0.6.3-stable" {
		t.Fatalf("MOS version: %+v", rep.MOSVersion)
	}
	if !rep.Log.Fallback {
		t.Fatalf("with no pool configured the log must be flagged as fallback: %+v", rep.Log)
	}

	if err := r.stop(t); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	if _, err := os.Lstat(cfg.SocketPath()); !os.IsNotExist(err) {
		t.Fatal("socket not removed after shutdown")
	}
	if _, err := os.Stat(filepath.Join(cfg.FallbackLogDir, config.LogFileName)); err != nil {
		t.Fatalf("log file missing: %v", err)
	}
}

func TestLocalHealthRestoresSavedClusterAddress(t *testing.T) {
	cfg := testConfig(t)
	r := start(t, cfg, Options{})
	waitHealthy(t, cfg)
	const endpoint = "[fd00::1]:9443"
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "peer-address"), []byte(endpoint), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	start(t, cfg, Options{})
	if got := waitHealthy(t, cfg).ClusterAddress; got != endpoint {
		t.Fatalf("restored address %q, want %q", got, endpoint)
	}
}

func TestIdentitySurvivesRestart(t *testing.T) {
	cfg := testConfig(t)

	r1 := start(t, cfg, Options{})
	first := waitHealthy(t, cfg)
	if err := r1.stop(t); err != nil {
		t.Fatal(err)
	}

	r2 := start(t, cfg, Options{})
	second := waitHealthy(t, cfg)
	if err := r2.stop(t); err != nil {
		t.Fatal(err)
	}
	if *first.NodeID != *second.NodeID || *first.PublicKeyFingerprint != *second.PublicKeyFingerprint {
		t.Fatalf("identity changed across restart: %s vs %s", *first.NodeID, *second.NodeID)
	}
}

func TestSecondInstanceIsRefusedAndFirstUnaffected(t *testing.T) {
	cfg := testConfig(t)
	r := start(t, cfg, Options{})
	before := waitHealthy(t, cfg)

	err := Run(context.Background(), cfg, Options{})
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Run returned %v, want ErrAlreadyRunning", err)
	}
	after, err := query(t, cfg)
	if err != nil || after.Status != health.StatusOK || *after.NodeID != *before.NodeID {
		t.Fatalf("first instance disturbed: %+v err=%v", after, err)
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}

	// With the first one gone the lock is free again.
	r2 := start(t, cfg, Options{})
	waitHealthy(t, cfg)
	_ = r2.stop(t)
}

func TestRegularFileAtSocketPathIsNotDeleted(t *testing.T) {
	cfg := testConfig(t)
	r1 := start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if err := r1.stop(t); err != nil {
		t.Fatal(err)
	}
	// Something that is not a socket sits at the socket path.
	stale := cfg.SocketPath()
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A regular file is not a stale socket: the agent must refuse, not delete it.
	err := Run(context.Background(), cfg, Options{})
	if err == nil || errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("want a socket error, got %v", err)
	}
	if _, serr := os.Stat(stale); serr != nil {
		t.Fatal("agent deleted a file that was not a socket")
	}
}

func TestWaitsForStatePoolThenCreatesIdentity(t *testing.T) {
	cfg := testConfig(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	cfg.StateDir = filepath.Join(pool, "nodecontrol")
	// Not mounted: mountinfo has only the root filesystem.

	r := start(t, cfg, Options{InitialBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	waitFor(t, "degraded while the pool is missing", func() bool {
		rep, err := query(t, cfg)
		return err == nil && rep.Status == health.StatusDegraded && rep.Identity.State == "error"
	})
	// Nothing may have been written to the unmounted path.
	if _, err := os.Stat(cfg.PoolsRoot); !os.IsNotExist(err) {
		t.Fatalf("agent wrote under the pools root before the pool was mounted: %v", err)
	}

	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+"91 28 8:17 / "+pool+" rw - ext4 /dev/sdb1 rw\n")
	rep := waitHealthy(t, cfg)
	if rep.NodeID == nil {
		t.Fatal("no node id after the pool appeared")
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "identity.json")); err != nil {
		t.Fatalf("identity not written to the pool: %v", err)
	}
	_ = r.stop(t)
}

func TestCorruptIdentityIsReportedNotRegenerated(t *testing.T) {
	cfg := testConfig(t)
	r1 := start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if err := r1.stop(t); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.StateDir, "node.key")); err != nil {
		t.Fatal(err)
	}

	r2 := start(t, cfg, Options{InitialBackoff: 20 * time.Millisecond})
	waitFor(t, "identity error", func() bool {
		rep, err := query(t, cfg)
		return err == nil && rep.Identity.State == "error" && rep.Status == health.StatusDegraded
	})
	time.Sleep(100 * time.Millisecond) // give a wrongly retrying loop time to act
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "node.key")); !os.IsNotExist(err) {
		t.Fatal("agent regenerated the key of an existing identity")
	}
	_ = r2.stop(t)
}

func TestReopenLogSignal(t *testing.T) {
	cfg := testConfig(t)
	reopen := make(chan struct{}, 1)
	r := start(t, cfg, Options{ReopenLog: reopen})
	waitHealthy(t, cfg)

	logPath := filepath.Join(cfg.FallbackLogDir, config.LogFileName)
	if err := os.Rename(logPath, logPath+".rotated"); err != nil {
		t.Fatal(err)
	}
	reopen <- struct{}{}
	waitFor(t, "a fresh log file after reopen", func() bool {
		b, err := os.ReadFile(logPath)
		return err == nil && len(b) > 0
	})
	_ = r.stop(t)
}

func TestLockRefusesUnsafeRuntimePaths(t *testing.T) {
	for _, kind := range []string{"directory symlink", "shared directory", "lock symlink", "lock hard link", "shared lock", "FIFO"} {
		t.Run(kind, func(t *testing.T) {
			dir := testutil.RunDir(t)
			path := filepath.Join(dir, "agent.lock")
			target := filepath.Join(filepath.Dir(dir), "target")
			var err error
			switch kind {
			case "directory symlink":
				err = os.Symlink(dir, target)
				path = filepath.Join(target, "agent.lock")
			case "shared directory":
				err = os.Chmod(dir, 0755)
			case "lock symlink":
				err = os.Symlink(target, path)
			case "lock hard link":
				if err = os.WriteFile(target, nil, 0600); err == nil {
					err = os.Link(target, path)
				}
			case "shared lock":
				if err = os.WriteFile(path, nil, 0600); err == nil {
					err = os.Chmod(path, 0660)
				}
			case "FIFO":
				err = syscall.Mkfifo(path, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			lock, err := acquireLock(path)
			if err == nil {
				lock.Close()
				t.Fatal("accepted unsafe path")
			}
		})
	}
}
