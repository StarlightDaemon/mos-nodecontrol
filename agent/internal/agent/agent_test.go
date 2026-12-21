package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const rootOnlyMountinfo = "28 1 0:25 / / rw - rootfs rootfs rw\n"

// testConfig returns a configuration confined to a temp dir.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.LAN = false // tests never open the LAN port; see TestLANWiringWithInjectedNetwork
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

// quietConn is a multicast socket nobody else is on.
type quietConn struct{ closed chan struct{} }

func (c quietConn) Receive([]byte) (int, netip.Addr, error) {
	<-c.closed
	return 0, netip.Addr{}, net.ErrClosed
}
func (c quietConn) Send([]byte) error { return nil }
func (c quietConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

func discoveryState(t *testing.T, cfg *config.Config) federation.State {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := health.QueryPath(ctx, cfg.SocketPath(), "/discovery")
	if err != nil {
		t.Fatal(err)
	}
	var s federation.State
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A fresh node picks its cluster address, starts the peer listener with no
// peers and keeps enrollment closed until an administrator opens it. The network is
// injected: a route table file, a Unix socket and an in-memory packet socket.
func TestLANWiringWithInjectedNetwork(t *testing.T) {
	cfg := testConfig(t)
	cfg.LAN = true
	address := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, 5}), federation.PeerPort)
	bridge := netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 17, 0, 1}), 16)
	routes := filepath.Join(filepath.Dir(cfg.StateDir), "route")
	testutil.WriteFile(t, routes, "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n"+
		"eth0\t00000000\t0100000A\t0003\t0\t0\t0\t00000000\n")
	network := &federation.Network{RoutePath: routes, Interfaces: func() ([]federation.NetInterface, error) {
		return []federation.NetInterface{
			{Name: "eth0", Index: 2, Prefixes: []netip.Prefix{netip.PrefixFrom(address.Addr(), 24)}},
			{Name: "docker0", Index: 3, Prefixes: []netip.Prefix{bridge}},
			{Name: "lxcbr0", Index: 4, Prefixes: []netip.Prefix{bridge}},
		}, nil
	}}
	listened := make(chan string, 4)
	opened := make(chan netip.Addr, 4)
	opts := Options{Network: network,
		Listen: func(addr string) (net.Listener, error) {
			listened <- addr
			return net.Listen("unix", filepath.Join(cfg.RunDir, "peer.sock"))
		},
		OpenDiscovery: func(_ federation.NetInterface, local netip.Addr) (federation.PacketConn, error) {
			opened <- local
			return quietConn{make(chan struct{})}, nil
		}}
	r := start(t, cfg, opts)
	report := waitHealthy(t, cfg)
	for deadline := time.Now().Add(3 * time.Second); report.ClusterAddress == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		report = waitHealthy(t, cfg)
	}
	if report.ClusterAddress != address.String() {
		t.Fatalf("cluster address %q, want %q chosen automatically", report.ClusterAddress, address)
	}
	select {
	case got := <-listened:
		if got != address.String() {
			t.Fatal("listener on", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the peer listener did not start with zero peers")
	}
	select {
	case got := <-opened:
		if got != address.Addr() {
			t.Fatal("discovery on", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("discovery did not start")
	}
	state := discoveryState(t, cfg)
	for deadline := time.Now().Add(3 * time.Second); state.Discovery.State != "on" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		state = discoveryState(t, cfg)
	}
	if !state.PairingLocked || state.PairingUntil != "" || state.ClusterAddress != address.String() || state.Discovery.State != "on" || len(state.Choices) != 1 || state.Choices[0] != address.String() || !state.AcceptIntroductions {
		t.Fatalf("state = %+v", state)
	}
	if got := waitHealthy(t, cfg).Discovery; got == nil || got.State != "on" {
		t.Fatalf("status discovery = %+v", got)
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}

	// With two addresses on the LAN interface nothing is chosen, and the
	// page is offered only the real LAN addresses.
	second := testConfig(t)
	second.LAN = true
	other := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, 6}), federation.PeerPort)
	network.Interfaces = func() ([]federation.NetInterface, error) {
		return []federation.NetInterface{
			{Name: "eth0", Index: 2, Prefixes: []netip.Prefix{netip.PrefixFrom(address.Addr(), 24), netip.PrefixFrom(other.Addr(), 24)}},
			{Name: "docker0", Index: 3, Prefixes: []netip.Prefix{bridge}},
		}, nil
	}
	opts.Listen = func(string) (net.Listener, error) {
		t.Error("listened without a cluster address")
		return nil, net.ErrClosed
	}
	start(t, second, opts)
	waitHealthy(t, second)
	state = discoveryState(t, second)
	if state.ClusterAddress != "" || len(state.Choices) != 2 || state.Choices[0] != address.String() || state.Choices[1] != other.String() || state.Discovery.State != "off" {
		t.Fatalf("ambiguous network: %+v", state)
	}
}

// The default test configuration keeps the agent off the network entirely.
func TestLANOffNeverChoosesAnAddress(t *testing.T) {
	cfg := testConfig(t)
	start(t, cfg, Options{
		Listen: func(string) (net.Listener, error) { t.Error("listened with the LAN off"); return nil, net.ErrClosed },
		OpenDiscovery: func(federation.NetInterface, netip.Addr) (federation.PacketConn, error) {
			t.Error("discovery opened with the LAN off")
			return nil, net.ErrClosed
		}})
	if got := waitHealthy(t, cfg); got.ClusterAddress != "" || (got.Discovery != nil && got.Discovery.State != "off") {
		t.Fatalf("report = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "peer-address")); !os.IsNotExist(err) {
		t.Fatal("an address was chosen with the LAN off")
	}
}

// System metrics need neither the LAN nor a finished setup: the sampler
// starts with the agent and answers on the local socket.
func TestMetricsOnLocalSocketWithLANOff(t *testing.T) {
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	read := func(path string, into any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw, err := health.QueryPath(ctx, cfg.SocketPath(), path)
		if err != nil {
			t.Fatal(path, err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(path, err)
		}
	}
	var local federation.NodeMetrics
	waitFor(t, "the first sample", func() bool {
		read("/metrics/local", &local)
		return local.Current != nil
	})
	if local.NodeID == "" || local.Static == nil || local.Static.Threads == 0 || local.Current.MemoryTotal == 0 || local.Series == nil || local.Series.Len() == 0 || local.Epoch == "" {
		t.Fatalf("local metrics: %+v", local)
	}
	var all federation.ClusterMetrics
	read("/metrics/cluster", &all)
	if !all.Ready || len(all.Nodes) != 1 || !all.Nodes[0].Local || all.Nodes[0].Series.Len() == 0 || all.Cursor == "" {
		t.Fatalf("cluster metrics: %+v", all)
	}
	var next federation.ClusterMetrics
	read("/metrics/cluster?since="+all.Cursor, &next)
	if next.Nodes[0].Series.Full || next.Nodes[0].Series.Len() != 0 {
		t.Fatalf("delta: %+v", next.Nodes[0].Series)
	}
	var now federation.ClusterMetrics
	read("/metrics/cluster?current=1", &now)
	if now.Nodes[0].Series != nil || now.Nodes[0].Current == nil {
		t.Fatalf("current only: %+v", now.Nodes[0])
	}
}

// A normal restart or boot after a restore must not reopen discovery.
func TestPluginRestartClosesPairing(t *testing.T) {
	cfg := testConfig(t)
	first := start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if _, err := local(t, cfg, "POST", "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	if federation.PairingLocked(cfg.StateDir) {
		t.Fatal("setup did not open pairing")
	}
	if err := first.stop(t); err != nil {
		t.Fatal(err)
	}
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if !federation.PairingLocked(cfg.StateDir) || !discoveryState(t, cfg).PairingLocked {
		t.Fatal("plugin restart reopened enrollment")
	}
}
