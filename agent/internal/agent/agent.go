// Package agent runs the node agent: single-instance lock, logging, node
// identity and the health server.
//
// Start-up never blocks on the network or on a pool. The health server comes
// up first and reports "starting" or "degraded" while the identity is
// established in the background, retrying with backoff until the state
// directory's pool is mounted.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"crypto/rand"
	"encoding/hex"
	"encoding/json"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/logging"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

// ErrAlreadyRunning means another agent holds the instance lock.
var ErrReconfigure = errors.New("restart with selected task pool")

var ErrAlreadyRunning = errors.New("another nodecontrold instance is already running")

// Options tunes Run. The zero value gives production behaviour.
type Options struct {
	// ReopenLog, when it receives a value, makes the agent reopen its log file.
	ReopenLog <-chan struct{}
	// InitialBackoff and MaxBackoff pace identity retries (default 1s and 60s).
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	// MaxLogBytes caps the log file size (default 1 MiB).
	MaxLogBytes int64
	// Network, Listen and OpenDiscovery replace the host's interfaces, the
	// TCP peer listener and the multicast socket. Tests set all three; nil
	// means the real network.
	Network       *federation.Network
	Listen        func(address string) (net.Listener, error)
	OpenDiscovery func(federation.NetInterface, netip.Addr) (federation.PacketConn, error)
	// Dial replaces how this server connects to others (tests).
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Split runs everything that talks to the network in a second,
	// unprivileged process (docs/PRIVSEP.md). The agent's entry point sets
	// it unless the settings say "privsep": false.
	Split bool
	// AddressCheck is how often a paired server checks that it still has
	// its cluster address (default one minute).
	AddressCheck time.Duration
	// launch replaces how the network process is started (tests).
	launch launcher
}

// Run runs the agent until ctx is cancelled. It returns ErrAlreadyRunning
// (wrapped) when another instance holds the lock, and nil after a clean
// shutdown.
func Run(ctx context.Context, cfg *config.Config, opts Options) error {
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = time.Second
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = time.Minute
	}

	lock, err := acquireLock(cfg.LockPath())
	if err != nil {
		return err
	}
	defer lock.Close()

	collector := health.NewCollector(cfg, time.Now())
	for _, w := range cfg.Warnings {
		collector.AddWarning(w)
	}

	// Logging. A failure here degrades the report but does not stop the agent.
	destination := logging.NewDestination(cfg, opts.MaxLogBytes)
	defer destination.Close()
	selectLog := func(reopen bool) bool {
		path, warning := destination.Select(reopen)
		collector.SetLog(path, path == filepath.Join(cfg.FallbackLogDir, config.LogFileName), warning)
		return warning == "" || cfg.LogPool == ""
	}
	ready := selectLog(false)
	log := logging.NewLogger(destination)
	log.Info("starting", "version", version.Version, "commit", version.Commit, "state_dir", cfg.StateDir)
	var retryLog <-chan time.Time
	if !ready {
		retryLog = time.After(opts.InitialBackoff)
	}
	logBackoff := opts.InitialBackoff
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}

	// Background work (identity, pairing, discovery, scans) ends with runCtx.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	overview := federation.NewOverview(cfg.StateDir, collector.Report)
	overview.Inventory = inventory.New(cfg.MOSAPIBase)
	overview.Address = func() string { return federation.ListenAddress(cfg.StateDir, cfg.PeerListen) }
	if opts.Network != nil {
		overview.Net = *opts.Network
	}
	overview.Listen = opts.Listen
	// System metrics: sampled from /proc and /sys, kept in memory only. This
	// works before setup and with the LAN switched off; peers are asked for
	// theirs only when a page wants them.
	sampler := metrics.New(metrics.Options{
		MountInfo: cfg.MountInfoPath,
		Primary:   overview.PrimaryInterface,
		Virtual:   federation.InternalInterface,
		KnownPool: func() (string, string) { return cfg.LogPool, cfg.PoolMountPath() },
	})
	overview.Metrics = sampler
	samplerDone := make(chan struct{})
	go func() { defer close(samplerDone); sampler.Run(runCtx) }()
	say := func(msg string, args ...any) { log.Info(msg, args...) }
	// The activity record: in memory until the task store on the pool opens.
	var runID [8]byte
	_, _ = rand.Read(runID[:])
	activity := audit.New(hex.EncodeToString(runID[:]))
	answer := func(epoch string, since uint64) audit.Answer { return activity.Since(epoch, since, audit.MaxAnswer) }
	notify := func(title, message string) {
		go func() { // best effort: MOS may have no notification socket
			_ = mos.NotifyMessage(runCtx, "/var/run/mos-notify.sock", title, message, "normal")
		}()
	}
	identified := func() bool { return collector.Report().NodeID != nil }
	// The network side: in this process, or in the unprivileged network
	// process when the agent was started with the split (docs/PRIVSEP.md).
	var nw network
	var split *splitNetwork
	if opts.Split {
		split = newSplitNetwork(cfg, opts, log, collector, overview, notify)
		split.helper.Activity, split.helper.Audit = answer, activity.Add
		split.audit = activity.Add
		nw = split
	} else {
		overview.UseDialer(opts.Dial)
		overview.Activity, overview.Audit = answer, activity.Add
		overview.Registry = auditedRegistry{federation.FileRegistry{Dir: cfg.StateDir}, activity.Add}
		nw = newNetSide(ctx, runCtx, overview, netOptions{
			Dir: cfg.StateDir, PeerListen: cfg.PeerListen, LAN: cfg.LAN, Discovery: cfg.Discovery,
			AcceptIntroductions: cfg.AcceptIntroductions, OpenDiscovery: opts.OpenDiscovery, AddressCheck: opts.AddressCheck,
			LongCode: cfg.LongPairingCode,
			Compatible: func() bool {
				version, err := mos.ReadRelease(cfg.MOSReleasePath)
				return err == nil && mos.Compatible(version)
			},
			Identified: identified, Log: say, Notify: notify,
			Warn: func(msg string, args ...any) { log.Warn(msg, args...) },
		})
		if !cfg.Privsep {
			collector.AddWarning("Privilege separation is switched off in the settings (\"privsep\": false): the part of the agent that talks to the network runs as root. Use this for diagnosis only.")
		}
	}
	reloadPeers := nw.Reload
	jobs := tasks.NewService(cfg, func(ctx context.Context) (string, error) {
		observations, err := nw.Observe(ctx)
		if err != nil {
			return "", err
		}
		reachable := 0
		for _, o := range observations {
			if o.Reachable {
				reachable++
			}
		}
		return fmt.Sprintf("%d of %d enrolled peers reachable", reachable, len(observations)), nil
	})
	ops := &control.Service{Config: cfg, Federation: overview, Write: inventory.New(cfg.MOSAPIBase), Jobs: jobs, NodeID: func() string {
		r := collector.Report()
		if r.NodeID == nil {
			return ""
		}
		return *r.NodeID
	}}
	ops.Audit, jobs.Audit = activity.Add, activity
	reconfigure := make(chan struct{}, 1)
	ops.ReloadConfig = func() {
		select {
		case reconfigure <- struct{}{}:
		default:
		}
	}
	ops.ReloadPeers = reloadPeers
	if split != nil {
		ops.Network = split
		split.helper.Control = ops.Peer
	} else {
		overview.Control = ops.Peer
	}
	jobs.Execute = ops.Execute
	if cfg.NotifyTasks {
		jobs.Notify = func(ctx context.Context, id, op, state string) {
			if err := mos.Notify(ctx, "/var/run/mos-notify.sock", id, op, state); err != nil {
				log.Warn("MOS notification unavailable", "task", id)
			}
		}
	}
	jobs.CanExecute = func() bool { return ops.Write.Available() && collector.Report().NodeID != nil }
	localReport := func() health.Report {
		report := collector.Report()
		if report.NodeID != nil {
			report.ClusterAddress = overview.Address()
			found := nw.DiscoveryStatus()
			report.Discovery = &health.Discovery{State: found.State, PeersSeen: found.PeersSeen}
		}
		state, warning := nw.Describe()
		if split == nil && !cfg.Privsep {
			state = "off (single process)"
		}
		report.NetworkProcess = state
		if warning != "" {
			report.Warnings = append(report.Warnings, warning)
		}
		return report
	}
	srv, err := health.Listen(cfg.SocketPath(), localReport, func(m *http.ServeMux) {
		nw.Routes(m, ops.Ready)
		m.HandleFunc("POST /peers/reload", func(w http.ResponseWriter, r *http.Request) { reloadPeers(); w.WriteHeader(http.StatusOK) })
		jobs.Register(m)
		m.HandleFunc("POST /control", ops.Local)
		m.HandleFunc("GET /desktop/challenge", ops.Challenge)
		m.HandleFunc("POST /desktop", ops.Desktop)
		m.HandleFunc("POST /browser", ops.Browser)
		m.HandleFunc("POST /browser/approve/{key}", ops.Approve)
		m.HandleFunc("POST /adopt/{id}", ops.Adopt)
		m.HandleFunc("POST /profiles", ops.RegisterProfile)
		m.HandleFunc("POST /write/unlock", func(w http.ResponseWriter, r *http.Request) {
			if overview.Inventory.Read(r.Context()).Status != "ok" {
				http.Error(w, "complete read-only discovery first", 409)
				return
			}
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4097))
			if err != nil {
				http.Error(w, "credential input rejected", 400)
				return
			}
			if err := ops.Write.Unlock(strings.TrimSuffix(string(b), "\n")); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			activity.Add(audit.ControlsEnabled, audit.Console, "", "")
			w.WriteHeader(200)
		})
		m.HandleFunc("POST /write/forget", func(w http.ResponseWriter, r *http.Request) {
			ops.Write.Forget()
			activity.Add(audit.ControlsDisabled, audit.Console, "", "")
			w.WriteHeader(200)
		})
		m.HandleFunc("GET /workloads", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(overview.Inventory.Read(r.Context()))
		})
		m.HandleFunc("POST /inventory/unlock", func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4097))
			if err != nil {
				http.Error(w, "invalid credential input", 400)
				return
			}
			if err := overview.Inventory.Unlock(strings.TrimSuffix(string(b), "\n")); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
		m.HandleFunc("POST /inventory/forget", func(w http.ResponseWriter, _ *http.Request) {
			overview.Inventory.Forget()
			w.WriteHeader(http.StatusOK)
		})
	})
	if err != nil {
		log.Error("cannot open health socket", "path", cfg.SocketPath(), "err", err)
		nw.Stop()
		return fmt.Errorf("health socket: %w", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	log.Info("health socket ready", "path", cfg.SocketPath())

	initCtx, cancelInit := runCtx, cancelRun
	jobsDone := make(chan struct{})
	go func() { defer close(jobsDone); jobs.Run(initCtx) }()
	nw.Begin(runCtx)
	initDone := make(chan struct{})
	go func() {
		defer close(initDone)
		if cfg.NeedsPoolSetup {
			return
		}
		establishIdentity(initCtx, cfg, collector, log, opts)
		if initCtx.Err() != nil || collector.Report().NodeID == nil {
			return
		}
		nw.Start(initCtx)
	}()

	var result error
loop:
	for {
		select {
		case <-ctx.Done():
			log.Info("shutdown requested")
			break loop
		case <-reconfigure:
			result = ErrReconfigure
			break loop
		case err := <-serveErr:
			if err != nil {
				log.Error("health server failed", "err", err)
				result = err
			}
			break loop
		case <-retryLog:
			retryLog = nil
			if !selectLog(false) {
				logBackoff = min(opts.MaxBackoff, 2*logBackoff)
				retryLog = time.After(logBackoff)
			} else {
				log.Info("pool logging available")
			}
		case <-opts.ReopenLog:
			if !selectLog(true) && retryLog == nil {
				retryLog = time.After(opts.InitialBackoff)
			}
			log.Info("log destination refreshed")
		}
	}

	cancelInit()
	<-initDone
	<-jobsDone
	<-samplerDone
	nw.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && result == nil {
		result = err
	}
	log.Info("stopped")
	return result
}

// establishIdentity loads or creates the node identity, waiting (with
// backoff) while the state directory's pool is not mounted. A corrupt
// identity is reported and not retried, because retrying cannot fix it.
func establishIdentity(ctx context.Context, cfg *config.Config, c *health.Collector, log *slog.Logger, opts Options) {
	backoff := opts.InitialBackoff
	var lastMsg string
	for {
		id, created, err := tryIdentity(cfg)
		if err == nil {
			if err := cfg.RememberLocation(id.NodeID); err != nil {
				c.SetIdentityError(fmt.Errorf("cannot preserve node identity location: %w", err))
				return
			}
			c.SetIdentity(id)
			log.Info("node identity ready", "node_id", id.NodeID, "fingerprint", id.Fingerprint, "created", created)
			for _, w := range id.Warnings {
				log.Warn(w)
			}
			return
		}
		c.SetIdentityError(err)
		if msg := err.Error(); msg != lastMsg {
			log.Warn("node identity not available", "err", err)
			lastMsg = msg
		}
		if errors.Is(err, identity.ErrCorrupt) || errors.Is(err, errPermanent) {
			log.Error("not retrying: operator action needed")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > opts.MaxBackoff {
			backoff = opts.MaxBackoff
		}
	}
}

var errPermanent = errors.New("permanent error")

func tryIdentity(cfg *config.Config) (*identity.Identity, bool, error) {
	if root := cfg.StatePoolRoot(); root != "" {
		mounted, err := mos.IsMountPoint(cfg.MountInfoPath, root)
		if err != nil {
			return nil, false, fmt.Errorf("cannot check whether %s is mounted: %w", root, err)
		}
		if !mounted {
			return nil, false, fmt.Errorf("waiting for %s to be mounted before using it for node state", root)
		}
	}
	if cfg.ExpectedNodeID != "" {
		id, err := identity.Existing(cfg.StateDir)
		if err != nil || id.NodeID != cfg.ExpectedNodeID {
			return nil, false, fmt.Errorf("%w: saved node identity missing or changed; restore its original state", errPermanent)
		}
		return id, false, nil
	}
	return identity.LoadOrCreate(cfg.StateDir)
}

// lockFile holds the single-instance lock for the life of the process.
type lockFile struct{ f *os.File }

func acquireLock(path string) (*lockFile, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("agent runtime directory must be private and owned by the service account")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	st, err = f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	stat := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		f.Close()
		return nil, errors.New("unsafe agent lock file")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return &lockFile{f: f}, nil
}

func (l *lockFile) Close() { l.f.Close() } // closing releases the flock
