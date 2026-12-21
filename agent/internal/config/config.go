// Package config loads the agent's configuration and enforces where it may
// keep its state.
//
// Precedence, lowest to highest: built-in defaults, the plugin settings file
// (non-secret values only), environment variables (used by tests and for
// local development).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Built-in defaults. See docs/mos-platform-notes.md for why the state
// directory is not inside the plugin's own folder.
const (
	DefaultStateDir = "/boot/optional/mos-nodecontrol"
	DefaultRunDir   = "/run/mos-nodecontrol"
	// DefaultPrivsepUser is the numeric user and group of the network
	// process. It has no account: see docs/PRIVSEP.md.
	DefaultPrivsepUser    = 60931
	DefaultSettingsPath   = "/boot/optional/plugins/nodecontrol/settings.json"
	DefaultLogDir         = "/var/log"
	DefaultMOSReleasePath = "/etc/mos-release.json"
	DefaultMountInfoPath  = "/proc/self/mountinfo"
	DefaultPoolsRoot      = "/mnt"

	// LogFileName is the agent's log file name in whichever directory is used.
	LogFileName = "nodecontrold.log"
	// PoolLogSubdir is the log directory inside a mounted pool.
	PoolLogSubdir = ".mos-nodecontrol/logs"
	// SocketName is the health socket's file name inside RunDir.
	SocketName = "agent.sock"
	// LockName is the single-instance lock file name inside RunDir.
	LockName = "nodecontrold.lock"
)

// Environment variables that override file settings.
const (
	EnvSettings  = "NODECONTROL_SETTINGS"
	EnvStateDir  = "NODECONTROL_STATE_DIR"
	EnvRunDir    = "NODECONTROL_RUN_DIR"
	EnvLogDir    = "NODECONTROL_LOG_DIR"
	EnvRelease   = "NODECONTROL_MOS_RELEASE"
	EnvMountInfo = "NODECONTROL_MOUNTINFO"
	EnvPoolsRoot = "NODECONTROL_POOLS_ROOT"
	// EnvLAN set to "off" keeps the agent off the network: no peer listener,
	// no discovery, no automatic cluster address. Tests and local development
	// use it; a development machine must never open the LAN port.
	EnvLAN = "NODECONTROL_LAN"
)

// Directories the agent must never use for its own state.
const (
	mosConfigDir   = "/boot/config"
	pluginStoreDir = "/boot/optional/plugins"
)

// ErrForbiddenStateDir is returned when the state directory is inside the
// MOS-owned configuration directory.
var ErrForbiddenStateDir = errors.New("state directory must not be inside " + mosConfigDir + " (owned by MOS)")

var poolNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Settings is the on-disk settings file. It holds non-secret values only.
type Settings struct {
	NotifyTasks bool   `json:"notifyTasks,omitempty"`
	MOSAPIBase  string `json:"mosAPIBase,omitempty"`
	PeerListen  string `json:"peerListen,omitempty"`
	// Discovery turns LAN announcements on or off; AcceptIntroductions lets
	// paired servers introduce other members of their cluster. Discovery
	// is enabled only while unlocked. Introductions require explicit opt-in.
	Discovery           *bool `json:"discovery,omitempty"`
	AcceptIntroductions *bool `json:"acceptIntroductions,omitempty"`
	// LongPairingCode asks for a 10-digit pairing code instead of 6 digits
	// in every pairing with this server. Optional; off when absent.
	LongPairingCode bool `json:"longPairingCode,omitempty"`
	// Privsep false runs everything in one root process, as 0.9.14 did
	// (diagnosis only). PrivsepUser replaces the network process's numeric
	// user and group. Both are optional (docs/PRIVSEP.md).
	Privsep     *bool   `json:"privsep,omitempty"`
	PrivsepUser *uint32 `json:"privsepUser,omitempty"`
	// SaveHistory false keeps the chart history in memory only. With it on
	// (the default) the history is written to the state directory on the
	// selected pool every HistorySaveMinutes (default 10, 1 to 1440).
	SaveHistory        *bool `json:"saveHistory,omitempty"`
	HistorySaveMinutes int   `json:"historySaveMinutes,omitempty"`
	// MetricsExportFile is a file on a pool that receives this server's
	// readings in the Prometheus text format once a minute. Empty (the
	// default) writes nothing (D-031).
	MetricsExportFile string `json:"metricsExportFile,omitempty"`
	// MetricsExportSeconds is how often the export file is written
	// (default 60, 15 to 3600; D-062).
	MetricsExportSeconds int `json:"metricsExportSeconds,omitempty"`
	// StateDir overrides where the node identity is kept.
	StateDir string `json:"stateDir"`
	// LogPool is the name of the pool whose mount should receive log files.
	LogPool string `json:"logPool"`
}

// Config is the resolved configuration.
type Config struct {
	NeedsPoolSetup bool
	ExpectedNodeID string
	locationPath   string
	NotifyTasks    bool
	MOSAPIBase     string
	PeerListen     string
	// LAN is false only when NODECONTROL_LAN=off (tests, local development).
	LAN bool
	// Discovery defaults to true. Automatic introductions default to false.
	Discovery           bool
	AcceptIntroductions bool
	// LongPairingCode asks for the 10-digit pairing code (default off).
	LongPairingCode bool
	// SaveHistory and HistorySaveEvery: chart history on the pool (default
	// on, every 10 minutes). MetricsExportFile: "" for no export.
	SaveHistory       bool
	HistorySaveEvery  time.Duration
	MetricsExportFile string
	// MetricsExportEvery: how often the export file is written (default a
	// minute).
	MetricsExportEvery time.Duration
	// Privsep is true unless the settings switch it off; PrivsepUser is the
	// network process's numeric user and group.
	Privsep        bool
	PrivsepUser    uint32
	SettingsPath   string
	StateDir       string
	RunDir         string
	LogPool        string
	FallbackLogDir string
	MOSReleasePath string
	MountInfoPath  string
	PoolsRoot      string

	// Warnings are non-fatal findings made while loading.
	Warnings []string
}

// Defaults returns the built-in configuration.
func Defaults() *Config {
	return &Config{
		SettingsPath:        DefaultSettingsPath,
		MOSAPIBase:          "http://127.0.0.1/api/v1",
		LAN:                 true,
		Discovery:           true,
		AcceptIntroductions: false,
		Privsep:             true,
		SaveHistory:         true,
		HistorySaveEvery:    10 * time.Minute,
		MetricsExportEvery:  time.Minute,
		PrivsepUser:         DefaultPrivsepUser,
		StateDir:            DefaultStateDir,
		RunDir:              DefaultRunDir,
		FallbackLogDir:      DefaultLogDir,
		MOSReleasePath:      DefaultMOSReleasePath,
		MountInfoPath:       DefaultMountInfoPath,
		PoolsRoot:           DefaultPoolsRoot,
	}
}

// Load resolves the configuration. getenv is normally os.Getenv. A missing
// settings file is fine; a malformed one is an error, so that a typo cannot
// silently move the node's identity somewhere else.
func Load(getenv func(string) string) (*Config, error) {
	c := Defaults()
	if v := getenv(EnvSettings); v != "" {
		c.SettingsPath = v
	}
	if !filepath.IsAbs(c.SettingsPath) {
		return nil, fmt.Errorf("settings path %q is not absolute", c.SettingsPath)
	}

	data, err := os.ReadFile(c.SettingsPath)
	switch {
	case err == nil:
		var s Settings
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, fmt.Errorf("settings file %s: %w", c.SettingsPath, err)
		}
		if s.StateDir != "" {
			c.StateDir = s.StateDir
		}
		c.NotifyTasks = s.NotifyTasks
		c.LogPool = s.LogPool
		c.PeerListen = s.PeerListen
		if s.Discovery != nil {
			c.Discovery = *s.Discovery
		}
		if s.AcceptIntroductions != nil {
			c.AcceptIntroductions = *s.AcceptIntroductions
		}
		c.LongPairingCode = s.LongPairingCode
		if s.SaveHistory != nil {
			c.SaveHistory = *s.SaveHistory
		}
		if s.HistorySaveMinutes != 0 {
			if s.HistorySaveMinutes < 1 || s.HistorySaveMinutes > 1440 {
				return nil, fmt.Errorf("settings file %s: historySaveMinutes must be between 1 and 1440", c.SettingsPath)
			}
			c.HistorySaveEvery = time.Duration(s.HistorySaveMinutes) * time.Minute
		}
		c.MetricsExportFile = s.MetricsExportFile
		if s.MetricsExportSeconds != 0 {
			if s.MetricsExportSeconds < 15 || s.MetricsExportSeconds > 3600 {
				return nil, fmt.Errorf("settings file %s: metricsExportSeconds must be between 15 and 3600", c.SettingsPath)
			}
			c.MetricsExportEvery = time.Duration(s.MetricsExportSeconds) * time.Second
		}
		if s.Privsep != nil {
			c.Privsep = *s.Privsep
		}
		if s.PrivsepUser != nil {
			if *s.PrivsepUser == 0 || *s.PrivsepUser == 1<<32-1 {
				return nil, fmt.Errorf("settings file %s: privsepUser must be between 1 and 4294967294", c.SettingsPath)
			}
			c.PrivsepUser = *s.PrivsepUser
		}
		if s.MOSAPIBase != "" {
			c.MOSAPIBase = s.MOSAPIBase
		}
	case errors.Is(err, os.ErrNotExist):
		// Defaults apply.
	default:
		return nil, fmt.Errorf("settings file %s: %w", c.SettingsPath, err)
	}

	if c.SettingsPath == DefaultSettingsPath {
		c.locationPath = recoveryPath
		if err := c.restoreLocation(c.locationPath); err != nil {
			return nil, err
		}
	}
	override := func(dst *string, env string) {
		if v := getenv(env); v != "" {
			*dst = v
		}
	}
	override(&c.StateDir, EnvStateDir)
	override(&c.RunDir, EnvRunDir)
	override(&c.FallbackLogDir, EnvLogDir)
	override(&c.MOSReleasePath, EnvRelease)
	override(&c.MountInfoPath, EnvMountInfo)
	override(&c.PoolsRoot, EnvPoolsRoot)
	if getenv(EnvLAN) == "off" {
		c.LAN = false
	}

	if err := c.validate(); err != nil {
		return nil, err
	}
	if c.locationPath != "" && c.StateDir == DefaultStateDir && c.LogPool == "" && c.ExpectedNodeID == "" {
		_, e := os.Lstat(filepath.Join(c.StateDir, "identity.json"))
		if errors.Is(e, os.ErrNotExist) {
			_, keyErr := os.Lstat(filepath.Join(c.StateDir, "node.key"))
			c.NeedsPoolSetup = errors.Is(keyErr, os.ErrNotExist)
		}
	}

	return c, nil
}

func (c *Config) validate() error {
	paths := map[string]*string{
		"stateDir":       &c.StateDir,
		"runDir":         &c.RunDir,
		"log directory":  &c.FallbackLogDir,
		"MOS release":    &c.MOSReleasePath,
		"mountinfo path": &c.MountInfoPath,
		"pools root":     &c.PoolsRoot,
	}
	for name, p := range paths {
		if !filepath.IsAbs(*p) {
			return fmt.Errorf("%s %q is not absolute", name, *p)
		}
		*p = filepath.Clean(*p)
	}

	if isUnder(c.StateDir, mosConfigDir) {
		return fmt.Errorf("%w: %s", ErrForbiddenStateDir, c.StateDir)
	}
	if isUnder(c.StateDir, pluginStoreDir) {
		c.Warnings = append(c.Warnings, "state directory is inside "+pluginStoreDir+
			"; MOS deletes the plugin's folder on uninstall, which would delete the node identity")
	}

	if c.MetricsExportFile != "" {
		p := c.MetricsExportFile
		rel, err := filepath.Rel(c.PoolsRoot, p)
		switch {
		case !filepath.IsAbs(p) || filepath.Clean(p) != p || !strings.HasSuffix(p, ".prom"):
			return fmt.Errorf("metricsExportFile %q must be a full path without \"..\" that ends in .prom", p)
		case err != nil || !isUnder(p, c.PoolsRoot) || strings.Count(rel, string(filepath.Separator)) < 1:
			return fmt.Errorf("metricsExportFile %q must be in a folder on a pool (under %s)", p, c.PoolsRoot)
		case isUnder(p, c.StateDir):
			return fmt.Errorf("metricsExportFile %q must not be inside the agent's own state folder", p)
		}
	}

	if c.LogPool != "" && !poolNameRE.MatchString(c.LogPool) {
		return fmt.Errorf("logPool %q is not a valid pool name", c.LogPool)
	}
	return nil
}

// SocketPath is the health socket.
func (c *Config) SocketPath() string { return filepath.Join(c.RunDir, SocketName) }

// LockPath is the single-instance lock file.
// NetDir is the network process's private working folder, beside RunDir
// (which that process cannot enter).
func (c *Config) NetDir() string { return filepath.Clean(c.RunDir) + "-net" }

func (c *Config) LockPath() string { return filepath.Join(c.RunDir, LockName) }

// PoolMountPath is where the configured log pool is expected to be mounted,
// or "" when no pool is configured.
func (c *Config) PoolMountPath() string {
	if c.LogPool == "" {
		return ""
	}
	return filepath.Join(c.PoolsRoot, c.LogPool)
}

// StatePoolRoot returns the pool mount point the state directory lives on,
// or "" when the state directory is not under the pools root. The agent must
// not create state there until that mount point is really mounted, or it would
// write into the RAM-backed root filesystem.
func (c *Config) StatePoolRoot() string {
	if !isUnder(c.StateDir, c.PoolsRoot) || filepath.Clean(c.StateDir) == filepath.Clean(c.PoolsRoot) {
		return ""
	}
	rel, err := filepath.Rel(c.PoolsRoot, c.StateDir)
	if err != nil {
		return ""
	}
	first := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	return filepath.Join(c.PoolsRoot, first)
}

// ExportPoolRoot is the mount point of the pool the metrics export file is
// on, or "" when no export is configured.
func (c *Config) ExportPoolRoot() string {
	if c.MetricsExportFile == "" {
		return ""
	}
	rel, err := filepath.Rel(c.PoolsRoot, c.MetricsExportFile)
	if err != nil {
		return ""
	}
	return filepath.Join(c.PoolsRoot, strings.SplitN(rel, string(filepath.Separator), 2)[0])
}

func isUnder(path, base string) bool {
	path, base = filepath.Clean(path), filepath.Clean(base)
	return path == base || strings.HasPrefix(path, base+string(filepath.Separator))
}
