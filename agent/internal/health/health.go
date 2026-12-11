// Package health builds the node's health report and serves it on a Unix
// socket. There is deliberately no TCP listener in 0.0.1.
package health

import (
	"os"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

// Overall status values.
const (
	StatusStarting = "starting" // identity not established yet
	StatusOK       = "ok"
	StatusDegraded = "degraded"
)

// PoolStatus describes the configured log pool.
type PoolStatus struct {
	Space     *mos.PoolSpace `json:"space,omitempty"`
	Name      *string        `json:"name"`
	State     string         `json:"state"` // unconfigured | mounted | not_mounted | unknown
	MountPath string         `json:"mount_path,omitempty"`
}

// IdentityStatus describes the node identity.
type IdentityStatus struct {
	State string `json:"state"` // pending | ok | error
	Error string `json:"error,omitempty"`
}

// LogStatus describes where the agent is logging.
type LogStatus struct {
	Path     string `json:"path,omitempty"`
	Fallback bool   `json:"fallback"` // true when logging to the RAM-backed fallback
}

// Discovery summarizes LAN discovery: on, off, disabled, error or unavailable,
// and how many other servers were heard recently.
type Discovery struct {
	State     string `json:"state"`
	PeersSeen int    `json:"peers_seen"`
}

// Report is the JSON document served at GET /health.
type Report struct {
	ClusterAddress string     `json:"cluster_address"`
	Discovery      *Discovery `json:"discovery,omitempty"`
	// NetworkProcess describes the unprivileged network process; empty when
	// the agent was not asked to run one (docs/PRIVSEP.md).
	NetworkProcess string `json:"network_process,omitempty"`
	// NetworkConfinement says whether the network process is confined to
	// its own folder: "landlock ABI <n>" or "none: <reason>" (OL-063).
	NetworkConfinement   string         `json:"network_confinement,omitempty"`
	NeedsPoolSetup       bool           `json:"needs_pool_setup,omitempty"`
	Hostname             string         `json:"hostname,omitempty"`
	Resources            mos.Resources  `json:"resources"`
	ObservedAt           string         `json:"observed_at"`
	Status               string         `json:"status"`
	PluginVersion        string         `json:"plugin_version"`
	NodeID               *string        `json:"node_id"`
	PublicKeyFingerprint *string        `json:"public_key_fingerprint"`
	StartedAt            string         `json:"started_at"`
	UptimeSeconds        int64          `json:"uptime_seconds"`
	MOSVersion           *string        `json:"mos_version"`
	MOSCompatible        *bool          `json:"mos_compatible"`
	Pool                 PoolStatus     `json:"pool"`
	Identity             IdentityStatus `json:"identity"`
	Log                  LogStatus      `json:"log"`
	Warnings             []string       `json:"warnings"`
	// PairingAutoLock is set while the automatic pairing lock is on, or
	// while a lock it made is in force (D-039). Absent: off.
	PairingAutoLock *PairingAutoLock `json:"pairing_auto_lock,omitempty"`
	// WorkloadControls is set once the server has its identity (D-081).
	// Only the local status has it; linked servers never see it.
	WorkloadControls *WorkloadControls `json:"workload_controls,omitempty"`
}

// WorkloadControls is what the local status says about workload controls,
// so that the page can connect again without a click (D-081).
type WorkloadControls struct {
	// Wanted: an administrator enabled workload controls and has not
	// locked them since. By itself it grants nothing.
	Wanted bool `json:"wanted"`
	// Session: the agent holds an unexpired MOS session for reading
	// workloads.
	Session bool `json:"session"`
	// Unlocked: workload controls are on now.
	Unlocked bool `json:"unlocked"`
}

// PairingAutoLock is what the status report says about the automatic
// pairing lock.
type PairingAutoLock struct {
	// Minutes is the chosen period; 0 when the setting is off.
	Minutes int `json:"minutes"`
	// At is when the lock will happen (RFC 3339), while the setting is on
	// and pairing is unlocked.
	At string `json:"at,omitempty"`
	// LockedAt and LockedAfter describe the last automatic lock while it is
	// still in force.
	LockedAt    string `json:"locked_at,omitempty"`
	LockedAfter int    `json:"locked_after,omitempty"`
	// Problem is set when the setting's file cannot be read. The automatic
	// lock is then off; a lock that is already on stays on.
	Problem string `json:"problem,omitempty"`
}

// Collector assembles reports from live state. It is safe for concurrent use.
type Collector struct {
	cfg     *config.Config
	started time.Time
	now     func() time.Time

	mu         sync.RWMutex
	id         *identity.Identity
	idErr      error
	logPath    string
	logFall    bool
	logWarning string
	warnings   []string
}

// NewCollector returns a collector for an agent that started at started.
func NewCollector(cfg *config.Config, started time.Time) *Collector {
	return &Collector{cfg: cfg, started: started, now: time.Now}
}

// SetIdentity records the established identity.
func (c *Collector) SetIdentity(id *identity.Identity) {
	c.mu.Lock()
	c.id, c.idErr = id, nil
	c.mu.Unlock()
}

// SetIdentityError records why the identity is not available yet.
func (c *Collector) SetIdentityError(err error) {
	c.mu.Lock()
	c.idErr = err
	c.mu.Unlock()
}

// SetLog records the log destination.
func (c *Collector) SetLog(path string, fallback bool, warning ...string) {
	c.mu.Lock()
	c.logPath, c.logFall = path, fallback
	c.logWarning = ""
	if len(warning) > 0 {
		c.logWarning = warning[0]
	}
	c.mu.Unlock()
}

// AddWarning records a standing warning.
func (c *Collector) AddWarning(w string) {
	c.mu.Lock()
	for _, have := range c.warnings {
		if have == w {
			c.mu.Unlock()
			return
		}
	}
	c.warnings = append(c.warnings, w)
	c.mu.Unlock()
}

// Report builds the current report.
func (c *Collector) Report() Report {
	c.mu.RLock()
	id, idErr := c.id, c.idErr
	logPath, logFall := c.logPath, c.logFall
	warnings := append([]string{}, c.warnings...)
	if c.logWarning != "" {
		warnings = append(warnings, c.logWarning)
	}
	c.mu.RUnlock()

	now := c.now()
	hostname, _ := os.Hostname()
	r := Report{Hostname: hostname, NeedsPoolSetup: c.cfg.NeedsPoolSetup,
		Resources:     mos.ReadResources(),
		ObservedAt:    now.UTC().Format(time.RFC3339),
		PluginVersion: version.Version,
		StartedAt:     c.started.UTC().Format(time.RFC3339),
		UptimeSeconds: int64(now.Sub(c.started).Seconds()),
		Log:           LogStatus{Path: logPath, Fallback: logFall},
	}
	degraded := false

	switch {
	case id != nil:
		r.Identity = IdentityStatus{State: "ok"}
		r.NodeID = &id.NodeID
		r.PublicKeyFingerprint = &id.Fingerprint
		warnings = append(warnings, id.Warnings...)
	case idErr != nil:
		r.Identity = IdentityStatus{State: "error", Error: idErr.Error()}
		degraded = true
	default:
		r.Identity = IdentityStatus{State: "pending"}
	}

	if v, err := mos.ReadRelease(c.cfg.MOSReleasePath); err == nil {
		ok := mos.Compatible(v)
		r.MOSVersion, r.MOSCompatible = &v, &ok
		if !ok {
			warnings = append(warnings, "MOS "+v+" is not supported; supported: "+mos.Supported())
			degraded = true
		}
	} else {
		warnings = append(warnings, "MOS version unknown: "+err.Error())
	}

	r.Pool = c.poolStatus(&degraded, &warnings)

	switch {
	case degraded:
		r.Status = StatusDegraded
	case id == nil:
		r.Status = StatusStarting
	default:
		r.Status = StatusOK
	}
	r.Warnings = warnings
	return r
}

func (c *Collector) poolStatus(degraded *bool, warnings *[]string) PoolStatus {
	path := c.cfg.PoolMountPath()
	if path == "" {
		return PoolStatus{State: "unconfigured"}
	}
	name := c.cfg.LogPool
	p := PoolStatus{Name: &name, MountPath: path}
	mounted, err := mos.IsMountPoint(c.cfg.MountInfoPath, path)
	switch {
	case err != nil:
		p.State = "unknown"
		*warnings = append(*warnings, "cannot determine pool mount state: "+err.Error())
	case mounted:
		p.State = "mounted"
		p.Space, err = mos.Space(path)
		if err != nil {
			*warnings = append(*warnings, "pool capacity unavailable: "+err.Error())
		}
	default:
		p.State = "not_mounted"
		*degraded = true
		*warnings = append(*warnings, "pool "+name+" is not mounted")
	}
	return p
}
