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

	"encoding/json"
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
	listener := federation.NewListener(overview)
	defer listener.Stop()
	say := func(msg string, args ...any) { log.Info(msg, args...) }
	discovery := federation.NewDiscovery(overview)
	discovery.Log, discovery.Base = say, runCtx
	if opts.OpenDiscovery != nil {
		discovery.Open = opts.OpenDiscovery
	}
	pairing := federation.NewPairing(overview)
	pairing.Log, pairing.AcceptIntroductions = say, cfg.AcceptIntroductions
	pairing.Notify = func(title, message string) {
		go func() { // best effort: MOS may have no notification socket
			_ = mos.NotifyMessage(runCtx, "/var/run/mos-notify.sock", title, message, "normal")
		}()
	}
	overview.Pair, overview.Discovery = pairing, discovery
	// reloadPeers brings the LAN listener and discovery in line with the
	// node's state. It is cheap when nothing changed.
	reloadPeers := func() {
		version, err := mos.ReadRelease(cfg.MOSReleasePath)
		if !cfg.LAN || err != nil || !mos.Compatible(version) || collector.Report().NodeID == nil {
			listener.Stop()
			discovery.Stop()
			return
		}
		if chosen, err := overview.Net.AutoSelect(cfg.StateDir, cfg.PeerListen); err == nil && chosen != "" {
			log.Info("cluster address chosen automatically", "address", chosen)
		}
		address := overview.Address()
		listener.Reload(ctx, address, func(err error) { log.Warn("peer listener unavailable", "err", err) })
		discovery.Reload(runCtx, address, cfg.Discovery)
	}
	pairing.Reload = reloadPeers
	jobs := tasks.NewService(cfg, func(ctx context.Context) (string, error) {
		observations, err := overview.Observe(ctx)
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
	reconfigure := make(chan struct{}, 1)
	ops.ReloadConfig = func() {
		select {
		case reconfigure <- struct{}{}:
		default:
		}
	}
	ops.ReloadPeers = reloadPeers
	overview.Control = ops.Peer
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
			found := discovery.Status()
			report.Discovery = &health.Discovery{State: found.State, PeersSeen: found.PeersSeen}
		}
		return report
	}
	srv, err := health.Listen(cfg.SocketPath(), localReport, func(m *http.ServeMux) {
		m.Handle("GET /federation", overview)
		m.HandleFunc("GET /metrics/{scope}", overview.ServeMetrics)
		m.HandleFunc("GET /metrics/{scope}/{id}", overview.ServeMetrics)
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
			w.WriteHeader(200)
		})
		m.HandleFunc("POST /write/forget", func(w http.ResponseWriter, r *http.Request) { ops.Write.Forget(); w.WriteHeader(200) })
		// Read-only discovery and pairing state for the page: public LAN data.
		state := func(w http.ResponseWriter, _ *http.Request) {
			if collector.Report().NodeID != nil {
				// The network may have come up, or the address changed, since
				// the agent started. An unpaired node follows it.
				if peers, err := federation.Peers(cfg.StateDir); overview.Address() == "" || (err == nil && len(peers) == 0) {
					reloadPeers()
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(overview.State(version.Version))
		}
		m.HandleFunc("GET /discovery", state)
		m.HandleFunc("POST /discovery/query", func(w http.ResponseWriter, r *http.Request) {
			_ = discovery.Query() // rate-limited; nothing to report when discovery is off
			state(w, r)
		})
		m.HandleFunc("GET /pairing", func(w http.ResponseWriter, _ *http.Request) {
			requests, outgoing, events := pairing.View()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"requests": requests, "outgoing": outgoing, "events": events})
		})
		m.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) { localPairing(w, r, ops, overview) })
		m.HandleFunc("POST /peers/reload", func(w http.ResponseWriter, r *http.Request) { reloadPeers(); w.WriteHeader(http.StatusOK) })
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
		return fmt.Errorf("health socket: %w", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	log.Info("health socket ready", "path", cfg.SocketPath())

	initCtx, cancelInit := runCtx, cancelRun
	jobsDone := make(chan struct{})
	go func() { defer close(jobsDone); jobs.Run(initCtx) }()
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
		pairing.Start(initCtx)
		reloadPeers()
		// Without a cluster address the network may simply not be up yet.
		// Look again for the first ten minutes, then leave it to the page.
		for wait, waited := 5*time.Second, time.Duration(0); overview.Address() == "" && waited < 10*time.Minute; wait = min(time.Minute, 2*wait) {
			select {
			case <-initCtx.Done():
				return
			case <-time.After(wait):
			}
			waited += wait
			reloadPeers()
		}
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
	discovery.Stop()
	pairing.Wait()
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

// localPairing is the console path for pairing (nodecontrold pair ...). The
// local socket admits only the service account, as for POST /control.
func localPairing(w http.ResponseWriter, r *http.Request, ops *control.Service, overview *federation.Overview) {
	var req struct{ Action, ID, Address string }
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err == nil {
		err = ops.Ready()
	}
	var out any = true
	if err == nil {
		switch req.Action {
		case "request":
			ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
			defer cancel()
			out, err = overview.Pair.Request(ctx, "", "", req.Address)
		case "all":
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			out, err = overview.PairAll(ctx)
		case "lock", "unlock":
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			err = overview.Pair.SetLocked(ctx, req.Action == "lock")
		case "approve":
			err = overview.Pair.Approve(req.ID)
		case "decline":
			err = overview.Pair.Decline(req.ID)
		case "cancel":
			err = overview.Pair.Cancel(r.Context(), req.ID)
		case "scan":
			err = overview.Discovery.StartScan()
		default:
			err = errors.New("unknown pairing action")
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
