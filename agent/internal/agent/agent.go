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

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/logging"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/usage"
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
	// NotifySocket is MOS's notification socket and AlertInterval the pause
	// between two rounds of alert checks (tests; defaults apply when empty).
	NotifySocket  string
	AlertInterval time.Duration
	// AutoLockEvery replaces the pause between two looks at whether the
	// automatic pairing lock is due (tests; 30 seconds when empty).
	AutoLockEvery time.Duration
	// HistoryEvery and ExportEvery replace the pause between two history
	// saves and two metrics export files (tests).
	HistoryEvery time.Duration
	ExportEvery  time.Duration
	// StorageRoot replaces "/" for the storage report's files (tests).
	StorageRoot string
	// CgroupRoot replaces /sys/fs/cgroup and UsageDocker the docker listing
	// for per-workload usage (tests).
	CgroupRoot  string
	UsageDocker func(context.Context) (string, error)
	// plainPools says the pools are plain folders, not mounted filesystems
	// (tests).
	plainPools bool
	// launch replaces how the network process is started (tests).
	launch launcher
	// GateProgram is the decision program copied beside the LXC start
	// checks (default /usr/bin/nodecontrold; tests).
	GateProgram string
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
	if cfg.ExpectedNodeID != "" {
		// The boot device says this server's identity lives on the pool:
		// from the first step the pool keeps its plugin folder, so logging
		// and the task service do not create a fresh one where a renamed
		// folder belongs, and "put it back" stays possible (candidate
		// review M-05, OL-062).
		mos.KeepPrivateFolder(cfg.StatePoolRoot())
	}

	collector := health.NewCollector(cfg, time.Now())
	if err := control.HelperPython(); err != nil {
		collector.AddWarning(err.Error())
	}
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
	if err := control.HelperPython(); err != nil {
		log.Warn(err.Error())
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
	if opts.NotifySocket == "" {
		opts.NotifySocket = "/var/run/mos-notify.sock"
	}
	if opts.AutoLockEvery <= 0 {
		opts.AutoLockEvery = defaultAutoLockEvery
	}
	if opts.AlertInterval <= 0 {
		opts.AlertInterval = alerts.Interval
	}
	notify := func(title, message string) {
		go func() { // best effort: MOS may have no notification socket
			_ = mos.NotifyMessage(runCtx, opts.NotifySocket, title, message, "normal")
		}()
	}
	// Alerts: everything is off until an administrator turns it on.
	watch := alerts.New()
	watch.Audit = activity.Add
	watch.Notify = func(title, message string) error {
		return mos.NotifyMessage(runCtx, opts.NotifySocket, title, message, mos.PriorityNormal)
	}
	watch.NotifyWarning = func(title, message string) error {
		return mos.NotifyMessage(runCtx, opts.NotifySocket, title, message, mos.PriorityWarning)
	}
	watch.Self = func() (string, string) {
		r := collector.Report()
		if r.NodeID == nil {
			return "", r.Hostname
		}
		return *r.NodeID, r.Hostname
	}
	alertsChanged := make(chan struct{}, 1)
	loadAlerts := func() {
		s, err := alerts.Load(cfg.StateDir)
		problem := ""
		if err != nil {
			problem = "The notification settings could not be read, so no notices are sent: " + err.Error()
			log.Warn("alert settings unreadable; alerts are off", "err", err)
		}
		watch.Use(s, problem)
		select {
		case alertsChanged <- struct{}{}:
		default:
		}
	}
	loadAlerts()
	identified := func() bool { return collector.Report().NodeID != nil }
	// Storage health (D-063): read from MOS's own files every half hour.
	// The small pool record is written only into a state folder on a
	// mounted pool.
	disks := storage.New(storage.Options{
		Root: opts.StorageRoot,
		Pools: func() ([]metrics.Pool, bool) {
			cur := sampler.Current()
			if cur == nil {
				return nil, true
			}
			return cur.Pools, cur.PoolsPending
		},
		StateDir: func() string { return cfg.StateDir },
		Writable: func() bool {
			if !identified() || cfg.StatePoolRoot() == "" {
				return false
			}
			if opts.plainPools {
				return true
			}
			ok, err := mos.IsMountPoint(cfg.MountInfoPath, cfg.StatePoolRoot())
			return err == nil && ok
		},
		Warn: func(msg string, err error) { log.Warn(msg, "err", err) },
	})
	storageDone := make(chan struct{})
	go func() { defer close(storageDone); disks.Run(runCtx) }()
	// Per-workload usage (D-068): read from the control groups every 10
	// seconds, the list of workloads every minute.
	workloadUsage := usage.New(usage.Options{Root: opts.CgroupRoot, List: func(ctx context.Context) []usage.Target {
		return usageTargets(ctx, overview.Inventory, opts.UsageDocker)
	}})
	overview.Usage = workloadUsage.Answer
	usageDone := make(chan struct{})
	go func() { defer close(usageDone); workloadUsage.Run(runCtx) }()
	// The network side: in this process, or in the unprivileged network
	// process when the agent was started with the split (docs/PRIVSEP.md).
	var nw network
	var split *splitNetwork
	if opts.Split {
		split = newSplitNetwork(cfg, opts, log, collector, overview, notify, watch.Sending)
		split.helper.Activity, split.helper.Audit = answer, activity.Add
		split.helper.Storage = disks.Answer
		split.audit = activity.Add
		nw = split
	} else {
		overview.UseDialer(opts.Dial)
		overview.Activity, overview.Audit = answer, activity.Add
		overview.Storage = disks.Answer
		overview.Alerting = watch.Sending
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
	// Link changes made at the console wait in the state folder until the
	// agent takes them into the record (D-060): now, and at every reload
	// the console asks for.
	takeConsole := func() {
		if n, err := activity.TakePending(cfg.StateDir); err != nil {
			log.Warn("console changes could not be recorded", "err", err)
		} else if n > 0 {
			log.Info("console changes recorded", "count", n)
		}
	}
	takeConsole()
	reloadPeers := func() { takeConsole(); nw.Reload() }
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
	ops.Log = log
	ops.LogDestination = func() (string, bool) {
		active := collector.Report().Log
		return active.Path, active.Fallback
	}
	ops.SaveAlerts = func(s alerts.Settings) error {
		return saveAlerts(cfg.StateDir, s, watch.Settings, loadAlerts, activity.Add)
	}
	ops.TestAlert = watch.Test
	reconfigure := make(chan struct{}, 1)
	ops.ReloadConfig = func() {
		select {
		case reconfigure <- struct{}{}:
		default:
		}
	}
	ops.ReloadPeers = reloadPeers
	ops.Wake, ops.Away = nw.Wake, control.AwayFrom(nw.Observe)
	ops.Storage = disks.Answer
	ops.Activity = func(limit int) []audit.Entry { return activity.Since("", 0, limit).Entries }
	if split != nil {
		ops.Network = split
		split.helper.Control = ops.Peer
	} else {
		overview.Control = ops.Peer
	}
	jobs.Execute = ops.Execute
	// Task results: asked for in the Notifications section (since 0.9.16) or
	// with the older notifyTasks key of the settings file. The choice is read
	// when a task ends, so saving the section needs no restart.
	jobs.Notify = func(ctx context.Context, id, op, state string) {
		if !taskNotices(cfg, watch.Settings()) {
			return
		}
		if err := mos.Notify(ctx, opts.NotifySocket, id, op, state); err != nil {
			log.Warn("MOS notification unavailable", "task", id)
		}
	}
	jobs.CanExecute = func() bool { return ops.Write.Available() && collector.Report().NodeID != nil }
	localReport := func() health.Report {
		report := collector.Report()
		if report.NodeID != nil {
			report.ClusterAddress = overview.Address()
			found := nw.DiscoveryStatus()
			report.Discovery = &health.Discovery{State: found.State, PeersSeen: found.PeersSeen}
			report.PairingAutoLock = federation.AutoLockStatus(cfg.StateDir)
			// Read here, in the main process, from its own state folder.
			report.WorkloadControls = &health.WorkloadControls{Wanted: ops.ControlsWanted(), Session: overview.Inventory.Available(), Unlocked: ops.Write.Available()}
		}
		state, warning := nw.Describe()
		if split == nil && !cfg.Privsep {
			state = "off (single process)"
		}
		report.NetworkProcess = state
		if c, ok := nw.(interface{ Confinement() string }); ok {
			report.NetworkConfinement = c.Confinement()
		}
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
		m.HandleFunc("GET /alerts", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(watch.View())
		})
		m.HandleFunc("GET /suggestions", ops.ServeSuggestions)
		m.HandleFunc("GET /placement", ops.ServePlacement)
		m.HandleFunc("GET /remote-maintenance", ops.ServeRemote)
		m.HandleFunc("GET /deploy", ops.ServeDeploy)
		m.HandleFunc("GET /terminal", ops.ServeTerminal)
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
	// The alert checks: nothing runs, not even a timer, while every alert
	// is off. Otherwise one round a minute.
	alertsDone := make(chan struct{})
	go func() {
		defer close(alertsDone)
		for {
			var round <-chan time.Time
			var timer *time.Timer
			if watch.Settings().Any() {
				timer = time.NewTimer(opts.AlertInterval)
				round = timer.C
			}
			select {
			case <-runCtx.Done():
				if timer != nil {
					timer.Stop()
				}
				return
			case <-alertsChanged:
				if timer != nil {
					timer.Stop()
				}
				continue
			case <-round:
			}
			s := watch.Settings()
			var reading *alerts.Reading
			if s.Local() {
				reading = alertReading(collector.Report(), sampler.Current())
				if s.ParityDays != 0 || s.Forecast {
					reading.Storage = storageReading(disks.Answer())
				}
			}
			var peers []alerts.Peer
			if s.Peers && identified() {
				ctx, cancel := context.WithTimeout(runCtx, 20*time.Second)
				results, err := nw.Ping(ctx)
				cancel()
				if err == nil { // an error is "could not check", not "nobody answers"
					peers = make([]alerts.Peer, 0, len(results))
					for _, r := range results {
						peers = append(peers, alerts.Peer{Fingerprint: r.Fingerprint, NodeID: r.NodeID, Hostname: r.Hostname, OK: r.OK, Alerts: r.Alerts})
					}
				}
			}
			watch.Tick(reading, peers)
		}
	}()
	// The automatic pairing lock (D-039, off by default): a look every half
	// minute at whether its period is over. It can only turn the lock on.
	autoLockDone := make(chan struct{})
	go func() {
		defer close(autoLockDone)
		tick := time.NewTicker(opts.AutoLockEvery)
		defer tick.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
			}
			if !identified() {
				continue
			}
			due, minutes := federation.AutoLockDue(cfg.StateDir, time.Now())
			if !due {
				continue
			}
			ctx, cancel := context.WithTimeout(runCtx, 12*time.Second)
			err := nw.AutoLock(ctx)
			cancel()
			if err != nil {
				log.Warn("automatic pairing lock failed; it is tried again", "err", err)
				continue
			}
			if err := federation.AutoLockDone(cfg.StateDir, minutes, time.Now()); err != nil {
				log.Warn("automatic pairing lock: the note of it could not be saved", "err", err)
			}
			log.Info("pairing locked by this server", "after_minutes", minutes)
		}
	}()
	// Saved chart history and the optional metrics export file (D-031).
	// Both write only to a mounted pool, never to the boot disk.
	stateReady := make(chan struct{})
	keeperDone := make(chan struct{})
	go func() {
		defer close(keeperDone)
		keepHistory(runCtx, cfg, sampler, log, opts, stateReady, func() metrics.ExportInfo {
			r := collector.Report()
			info := metrics.ExportInfo{PluginVersion: r.PluginVersion}
			if r.MOSVersion != nil {
				info.MOSVersion = *r.MOSVersion
			}
			return info
		})
	}()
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
		close(stateReady)
		// The state folder is usable now. The settings were first read
		// before that, when a pool that mounts late reads as "all off".
		loadAlerts()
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
	<-storageDone
	<-usageDone
	<-alertsDone
	<-autoLockDone
	<-keeperDone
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
			// From now on the pool keeps its plugin folder (OL-062).
			mos.KeepPrivateFolder(cfg.StatePoolRoot())
			if err := cfg.RememberLocation(id.NodeID); err != nil {
				c.SetIdentityError(fmt.Errorf("cannot preserve node identity location: %w", err))
				return
			}
			// A full agent restart ends enrollment before either process can
			// advertise. Established links and workload permissions are separate.
			if err := federation.ClosePairingOnStartup(cfg.StateDir); err != nil {
				c.SetIdentityError(fmt.Errorf("cannot close pairing on startup: %w", err))
				return
			}
			c.SetIdentity(id)
			log.Info("node identity ready", "node_id", id.NodeID, "fingerprint", id.Fingerprint, "created", created)
			keepGates(cfg.StateDir, opts.GateProgram, log)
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
		// The boot device records that this server's identity lives here
		// (config.recoveryPath), so the pool keeps its plugin folder: no
		// fresh state is created in its place (OL-062, D-052).
		mos.KeepPrivateFolder(cfg.StatePoolRoot())
		id, err := identity.LoadExpected(cfg.StateDir, cfg.ExpectedNodeID)
		if err != nil || id.NodeID != cfg.ExpectedNodeID {
			return nil, false, fmt.Errorf("%w: saved node identity missing or changed; restore its original state. "+
				"This server's identity was kept in %s (recorded on the boot device in %s). If the plugin's folder on the pool was renamed or moved, "+
				"put it back and restart the plugin. Only if that pool was wiped on purpose: remove the record file and restart the plugin; "+
				"this server then starts as a new server with a new ID and must be paired again", errPermanent, cfg.StateDir, config.RecoveryPath)
		}
		return id, false, nil
	}
	return identity.LoadOrCreate(cfg.StateDir)
}

// saveAlerts stores the notification settings an administrator chose, makes
// them take effect, and writes a change to the activity record. Saving the
// same settings again records nothing.
func saveAlerts(dir string, s alerts.Settings, current func() alerts.Settings, reload func(), record func(kind, actor, subject, detail string)) error {
	before := current()
	if err := alerts.Save(dir, s); err != nil {
		return err
	}
	reload()
	if after := current(); after != before {
		record(audit.AlertSettings, audit.Administrator, "", after.Words())
	}
	return nil
}

// taskNotices says whether a finished or failed task is passed to MOS as a
// notification: asked for in the Notifications section, or with the older
// notifyTasks key of the settings file.
func taskNotices(cfg *config.Config, s alerts.Settings) bool {
	return cfg.NotifyTasks || s.Tasks
}

// defaultAutoLockEvery is how often the agent looks whether the automatic
// pairing lock is due. A variable so tests can shorten it.
var defaultAutoLockEvery = 30 * time.Second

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

// alertReading turns the status report and the latest sample into what the
// alert rules look at.
func alertReading(report health.Report, now *metrics.Current) *alerts.Reading {
	r := &alerts.Reading{PoolMissing: report.Pool.Name != nil && report.Pool.State == "not_mounted"}
	if now == nil {
		return r
	}
	for _, p := range now.Pools {
		// How full a pool is, as the page and `df` show it: without the
		// space its filesystem keeps back for root (D-038).
		used, ok := p.UsedPercent()
		if !ok {
			continue
		}
		if !r.PoolKnown || used > r.PoolPercent {
			r.PoolName, r.PoolPercent, r.PoolKnown = p.Name, used, true
		}
	}
	if now.Temp != nil {
		r.Temp, r.TempKnown = float64(*now.Temp), true
	}
	if now.MemoryTotal > 0 && now.MemoryAvail <= now.MemoryTotal {
		r.Memory, r.MemoryKnown = 100*float64(now.MemoryTotal-now.MemoryAvail)/float64(now.MemoryTotal), true
	}
	return r
}

// keepHistory restores the saved chart history once the state folder is
// usable, then saves it at the configured interval and once more when the
// agent stops, and writes the metrics export file if one is configured. It
// never writes when the pool in question is not mounted: the path would then
// be on the RAM-backed root filesystem or the boot disk.
func keepHistory(ctx context.Context, cfg *config.Config, sampler *metrics.Sampler, log *slog.Logger, opts Options, ready <-chan struct{}, info func() metrics.ExportInfo) {
	mounted := func(root string) bool {
		if root == "" {
			return false
		}
		ok, err := mos.IsMountPoint(cfg.MountInfoPath, root)
		return err == nil && ok
	}
	every := func(d, fallback time.Duration) time.Duration {
		if d > 0 {
			return d
		}
		return fallback
	}
	var save, export <-chan time.Time
	if cfg.MetricsExportFile != "" {
		t := time.NewTicker(every(opts.ExportEvery, exportEvery(cfg.MetricsExportEvery)))
		defer t.Stop()
		export = t.C
	}
	saving := false
	var lastSave, lastExport string
	say := func(last *string, what string, err error) {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != *last {
			if err != nil {
				log.Warn(what+" failed", "err", err)
			} else if *last != "" {
				log.Info(what + " works again")
			}
			*last = msg
		}
	}
	store := func() {
		if !saving || !mounted(cfg.StatePoolRoot()) {
			return
		}
		_, err := sampler.SaveHistory(cfg.StateDir)
		say(&lastSave, "saving the metrics history", err)
	}
	for {
		select {
		case <-ctx.Done():
			store()
			return
		case <-ready:
			ready = nil
			if !cfg.SaveHistory || !mounted(cfg.StatePoolRoot()) {
				continue
			}
			n, err := sampler.LoadHistory(cfg.StateDir)
			switch {
			case errors.Is(err, metrics.ErrDamaged):
				log.Warn("the saved metrics history was damaged and has been discarded; the charts start again from now")
			case err != nil:
				log.Warn("the saved metrics history could not be read", "err", err)
			case n > 0:
				log.Info("metrics history restored", "points", n)
			}
			saving = true
			t := time.NewTicker(every(opts.HistoryEvery, cfg.HistorySaveEvery))
			defer t.Stop()
			save = t.C
		case <-save:
			store()
		case <-export:
			data := sampler.Export(info())
			if data == nil || !mounted(cfg.ExportPoolRoot()) {
				continue
			}
			target := metrics.ExportTarget{PoolRoot: cfg.ExportPoolRoot(), Path: cfg.MetricsExportFile, AnyDevice: opts.plainPools}
			say(&lastExport, "writing the metrics export file", metrics.WriteExport(target, data))
		}
	}
}

// exportEvery is the configured interval of the export file, a minute when
// the configuration does not say (D-062).
func exportEvery(d time.Duration) time.Duration {
	if d <= 0 {
		return time.Minute
	}
	return d
}

// bootRoot is MOS's boot device (a variable for tests).
var bootRoot = "/boot"

// underBoot says whether dir is on the boot device, after following links.
func underBoot(dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	root := bootRoot
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	rel, err := filepath.Rel(root, filepath.Clean(dir))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// keepGates brings this server's LXC start checks up to date: checks written
// by older versions are rewritten in the current form (which names the
// container and still decides after an uninstall), and the decision program
// is copied beside them (HARDENING H2 and H3, D-077). It never removes a
// check; a failure is logged and leaves the checks as they were, which still
// refuse a start this server may not make.
func keepGates(dir, program string, log *slog.Logger) {
	if underBoot(dir) {
		// MOS makes /boot non-executable at boot, so checks there cannot
		// run anyway; nothing is written to the boot device (P-01; the
		// runtime helper refuses LXC steps there too).
		log.Warn("LXC start checks left as found: the state folder is on the boot device; finish setup on a pool")
		return
	}
	if program == "" {
		program = migration.InstalledProgram
	}
	rewritten, unknown, err := migration.RefreshGates(dir, control.ProfileNames(dir))
	if err != nil {
		log.Warn("LXC start checks not brought up to date", "err", err)
	} else if rewritten > 0 || unknown > 0 {
		log.Info("LXC start checks brought up to date", "rewritten", rewritten, "left_as_found", unknown)
	}
	if copied, err := migration.KeepGateProgram(dir, program); err != nil {
		log.Warn("decision program not kept beside the LXC start checks; after an uninstall they refuse every start", "err", err)
	} else if copied {
		log.Info("decision program kept beside the LXC start checks")
	}
}
