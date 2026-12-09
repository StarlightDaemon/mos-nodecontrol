// Package alerts decides when this server sends a MOS notification without
// anyone watching: a paired server stopped answering or came back, or one of
// this server's own readings stayed past a limit. Everything is off until an
// administrator turns it on (D-030, docs/ALERTS.md).
//
// The package holds the rules only. The agent feeds it one Tick a minute
// with fresh readings and liveness results; it never touches the network.
package alerts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

const (
	// File is the settings file in the state directory.
	File = "alerts.json"
	// Interval is how often the agent calls Tick while anything is on.
	Interval = time.Minute
	// A paired server is offline after Misses checks without an answer in a
	// row, and back after Goods answers in a row.
	Misses = 3
	Goods  = 2
	// StartupGrace applies when the administrator chose it (Settings.Grace,
	// D-061): a paired server that has not answered once since this server
	// began watching (agent start, or the notice turned on) is announced only
	// after this long without an answer, not after Misses checks, so a start
	// while the network or the other servers are still coming up stays quiet.
	StartupGrace = 10 * time.Minute
	// Cooldown is the least time between two notices about the same thing.
	Cooldown = time.Hour
	// handover is how long a server that is not the sender keeps an
	// unannounced change, in case the sender turns out to be gone too.
	handover = 5 * time.Minute
)

// How long a reading must stay past its limit before a notice is sent.
const (
	PoolWindow    = 5 * time.Minute
	TempWindow    = 5 * time.Minute
	MemoryWindow  = 10 * time.Minute
	MissingWindow = 2 * time.Minute
)

// Who sends notices about other servers.
const (
	SendAuto   = "auto"   // the lowest node ID among the servers that see each other
	SendAlways = "always" // this server, whatever the others do
	SendNever  = "never"  // never this server
)

// Settings is what the administrator chose on this server. The zero value
// turns everything off.
type Settings struct {
	Version int `json:"version"`
	// Peers: notify when a paired server stops answering or comes back.
	Peers bool `json:"peers"`
	// Send is SendAuto, SendAlways or SendNever; empty means SendAuto.
	Send string `json:"send"`
	// Limits on this server's own readings. Zero or false: no notice.
	PoolPercent   int  `json:"pool_percent"`   // a pool is at least this full
	CPUTemp       int  `json:"cpu_temp_c"`     // the CPU is at least this warm
	MemoryPercent int  `json:"memory_percent"` // memory in use is at least this
	PoolMissing   bool `json:"pool_missing"`   // the selected pool is not mounted
	// Tasks: notify when a task (a move, an evacuation, a restart) finishes
	// or fails. Left out when off, so a file without it reads and writes as
	// it did up to 0.9.15. The older notifyTasks key of the settings file
	// asks for the same and still works.
	Tasks bool `json:"tasks,omitempty"`
	// Grace: wait StartupGrace before calling a server offline that has not
	// answered since watching began (D-061). Left out when off, so the file
	// keeps the form older versions read.
	Grace bool `json:"grace,omitempty"`
	// ParityDays: notify when a pool with SnapRAID parity has had no
	// successful sync for this many days; Forecast: notify when a pool will
	// be full within ForecastDays at its recent rate (D-063). Both left out
	// when off.
	ParityDays int  `json:"parity_days,omitempty"`
	Forecast   bool `json:"forecast,omitempty"`
}

// Words describes the settings for the activity record, in fixed words and
// numbers only.
func (s Settings) Words() string {
	onOff := func(on bool) string {
		if on {
			return "on"
		}
		return "off"
	}
	limit := func(v int) string {
		if v == 0 {
			return "off"
		}
		return strconv.Itoa(v)
	}
	send := s.Send
	if send == "" {
		send = SendAuto
	}
	return "servers " + onOff(s.Peers) + ", sender " + send + ", pool " + limit(s.PoolPercent) + ", cpu " + limit(s.CPUTemp) +
		", memory " + limit(s.MemoryPercent) + ", pool missing " + onOff(s.PoolMissing) + ", tasks " + onOff(s.Tasks) + grace(s.Grace) + storageWords(s)
}

// grace is said only when on, so the words of settings without it stay as
// they were.
func grace(on bool) string {
	if on {
		return ", grace on"
	}
	return ""
}

// Normal returns s with defaults filled in, or an error that says which
// value is out of range.
func (s Settings) Normal() (Settings, error) {
	s.Version = 1
	if s.Send == "" {
		s.Send = SendAuto
	}
	if s.Send != SendAuto && s.Send != SendAlways && s.Send != SendNever {
		return s, errors.New("choose who sends notices about other servers: automatic, always this server, or never this server")
	}
	if s.PoolPercent != 0 && (s.PoolPercent < 50 || s.PoolPercent > 99) {
		return s, errors.New("the pool limit must be between 50 and 99 percent, or empty for no notice")
	}
	if s.CPUTemp != 0 && (s.CPUTemp < 40 || s.CPUTemp > 110) {
		return s, errors.New("the CPU temperature limit must be between 40 and 110 °C, or empty for no notice")
	}
	if s.MemoryPercent != 0 && (s.MemoryPercent < 50 || s.MemoryPercent > 99) {
		return s, errors.New("the memory limit must be between 50 and 99 percent, or empty for no notice")
	}
	if s.ParityDays != 0 && (s.ParityDays < 1 || s.ParityDays > 90) {
		return s, errors.New("the parity sync limit must be between 1 and 90 days, or empty for no notice")
	}
	return s, nil
}

// Local reports whether any limit on this server's own readings is set.
func (s Settings) Local() bool {
	return s.PoolPercent != 0 || s.CPUTemp != 0 || s.MemoryPercent != 0 || s.PoolMissing || s.ParityDays != 0 || s.Forecast
}

// Any reports whether there is anything to check at all.
func (s Settings) Any() bool { return s.Peers || s.Local() }

// Load reads the settings. A missing file means everything is off; a
// damaged one is an error and also leaves everything off.
func Load(dir string) (Settings, error) {
	raw, err := os.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return Settings{Version: 1, Send: SendAuto}, nil
	}
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	if len(raw) > 4096 || json.Unmarshal(raw, &s) != nil {
		return Settings{}, errors.New("the notification settings file is damaged")
	}
	if s, err = s.Normal(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// Save writes the settings through a temporary file.
func Save(dir string, s Settings) error {
	s, err := s.Normal()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(s)
	f, err := os.CreateTemp(dir, ".alerts-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(raw, '\n')); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, File))
}

// Peer is the result of one liveness check of one paired server.
type Peer struct {
	Fingerprint string `json:"fingerprint"`
	NodeID      string `json:"node_id"`
	Hostname    string `json:"hostname"`
	// OK: it answered. Alerts: it said it sends notices about other servers.
	OK     bool `json:"ok"`
	Alerts bool `json:"alerts"`
}

// Reading is this server's own state at one moment. A value that is not
// known (no temperature sensor, no pool) is left out with its Known flag.
type Reading struct {
	PoolName    string
	PoolPercent float64 // of the fullest pool
	PoolKnown   bool
	PoolMissing bool // a pool is selected and it is not mounted
	Temp        float64
	TempKnown   bool
	Memory      float64 // percent in use
	MemoryKnown bool
	// Storage is each pool's parity and forecast, when a storage notice is on.
	Storage []PoolStorage
}

// Active is one alert that is raised now, for the page.
type Active struct {
	Key     string `json:"key"`               // "offline", "pool-space", "cpu-temperature", "memory", "pool-missing"
	Subject string `json:"subject,omitempty"` // host name for "offline"
	Since   string `json:"since"`
	Text    string `json:"text"`
}

// View is what the page shows.
type View struct {
	Settings Settings `json:"settings"`
	Active   []Active `json:"active"`
	// Sender: this server would send the notice if a paired server went
	// offline now. Watching: how many paired servers are checked.
	Sender   bool `json:"sender"`
	Watching int  `json:"watching"`
	// Problem is set when the settings file could not be read.
	Problem string `json:"problem,omitempty"`
}

type peerState struct {
	node, host string
	state      string // "", "online", "offline"
	misses     int
	missSince  time.Time // first check of the current run of misses
	goods      int
	alerts     bool
	since      time.Time // of the current state
	pending    string    // "offline" or "back": a change nobody has announced yet
	pendingAt  time.Time
	noticed    time.Time // the last notice about this server
	told       bool      // the offline notice went out from here
}

type condition struct {
	over    time.Time // since when the reading is past the limit; zero: it is not
	under   int       // checks in a row back inside the limit
	raised  bool
	since   time.Time
	text    string
	noticed time.Time
	told    bool
}

// Engine applies the rules. It is safe for concurrent use.
type Engine struct {
	Now func() time.Time
	// Notify sends one MOS notification, best effort. Audit records an
	// alert in the activity record. Self returns this server's node ID and
	// host name.
	Notify func(title, message string) error
	// NotifyWarning sends a notice that an alert started (a server not
	// answering, a pool filling up), with MOS's "warning" priority. Nil
	// means Notify.
	NotifyWarning func(title, message string) error
	Audit         func(kind, actor, subject, detail string)
	Self          func() (node, host string)

	mu       sync.Mutex
	settings Settings
	problem  string
	peers    map[string]*peerState
	local    map[string]*condition
}

// New returns an engine with everything off.
func New() *Engine {
	return &Engine{Now: time.Now, Notify: func(string, string) error { return nil }, Audit: func(string, string, string, string) {},
		Self: func() (string, string) { return "", "this server" }, settings: Settings{Version: 1, Send: SendAuto},
		peers: map[string]*peerState{}, local: map[string]*condition{}}
}

// Use replaces the settings. What is switched off forgets its state, so
// switching it on again starts from scratch.
func (e *Engine) Use(s Settings, problem string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.settings, e.problem = s, problem
	if !s.Peers {
		e.peers = map[string]*peerState{}
	}
	for key := range e.local {
		if !e.wanted(key) {
			delete(e.local, key)
		}
	}
}

// Settings returns the settings in use.
func (e *Engine) Settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

// Sending reports whether this server sends notices about other servers at
// all. Paired servers are told, so they know whether to leave it to this one.
func (e *Engine) Sending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings.Peers && e.settings.Send != SendNever
}

func (e *Engine) wanted(key string) bool {
	switch key {
	case "pool-space":
		return e.settings.PoolPercent != 0
	case "cpu-temperature":
		return e.settings.CPUTemp != 0
	case "memory":
		return e.settings.MemoryPercent != 0
	case "pool-missing":
		return e.settings.PoolMissing
	}
	return e.wantedStorage(key)
}

const title = "MOS NodeControl"

// say sends a notice unless one about the same thing went out within the
// cool-down. It reports whether it was sent.
func (e *Engine) say(last *time.Time, now time.Time, message string) bool {
	if !last.IsZero() && now.Sub(*last) < Cooldown {
		return false
	}
	*last = now
	if e.NotifyWarning != nil {
		_ = e.NotifyWarning(title, message)
	} else {
		_ = e.Notify(title, message)
	}
	return true
}

// Tick applies one round of checks. reading is nil when no limit is set;
// peers is nil when notices about other servers are off.
func (e *Engine) Tick(reading *Reading, peers []Peer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.Now()
	self, host := e.Self()
	if e.settings.Peers && peers != nil {
		e.peersTick(now, self, host, peers)
	}
	if reading != nil {
		e.localTick(now, host, *reading)
	}
}

func (e *Engine) peersTick(now time.Time, self, host string, results []Peer) {
	seen := map[string]bool{}
	for _, r := range results {
		seen[r.Fingerprint] = true
		p := e.peers[r.Fingerprint]
		if p == nil {
			p = &peerState{since: now}
			e.peers[r.Fingerprint] = p
		}
		p.node = r.NodeID
		if r.Hostname != "" {
			p.host = r.Hostname
		}
		if r.OK {
			p.goods, p.misses, p.alerts = p.goods+1, 0, r.Alerts
			switch {
			case p.state == "":
				p.state, p.since = "online", now
			case p.state == "offline" && p.goods >= Goods:
				p.state, p.since = "online", now
				p.pending, p.pendingAt = "back", now
			}
		} else {
			if p.misses == 0 {
				p.missSince = now
			}
			p.misses, p.goods = p.misses+1, 0
			// With the start-up grace chosen, a server never reached since
			// watching began waits StartupGrace instead of Misses checks.
			due := p.state != "offline"
			if e.settings.Grace && p.state == "" && now.Sub(p.missSince) < StartupGrace {
				due = false
			}
			if due && p.misses >= Misses {
				p.state, p.since = "offline", now
				p.pending, p.pendingAt = "offline", now
			}
		}
	}
	for pin := range e.peers {
		if !seen[pin] {
			delete(e.peers, pin) // the link was removed
		}
	}
	for pin, p := range e.peers {
		if p.pending == "" {
			continue
		}
		if !e.sender(self, pin) {
			// Another server is expected to say it. If that server turns
			// out to be gone too, this one takes over on a later round.
			if now.Sub(p.pendingAt) >= handover {
				p.pending = ""
			}
			continue
		}
		name := p.host
		if name == "" {
			name = "A paired server"
		}
		if p.pending == "offline" {
			e.Audit(audit.AlertRaised, audit.Server, pin, "server offline")
			p.told = e.say(&p.noticed, now, fmt.Sprintf("%s is not answering. %s has not reached it for %d checks in a row.", name, host, p.misses))
		} else {
			e.Audit(audit.AlertCleared, audit.Server, pin, "server offline")
			// The good news is sent whenever the bad news was.
			if p.told || p.noticed.IsZero() {
				_ = e.Notify(title, fmt.Sprintf("%s is answering again. Seen from %s.", name, host))
			}
			p.told = false
		}
		p.pending = ""
	}
}

// sender reports whether this server is the one that announces a change of
// the server with fingerprint about: the lowest node ID among this server and
// the paired servers it can reach that send such notices. The server the
// news is about never counts.
func (e *Engine) sender(self, about string) bool {
	switch e.settings.Send {
	case SendNever:
		return false
	case SendAlways:
		return true
	}
	for pin, p := range e.peers {
		if pin != about && p.state == "online" && p.alerts && p.node < self {
			return false
		}
	}
	return true
}

func (e *Engine) localTick(now time.Time, host string, r Reading) {
	check := func(key string, on, known, over bool, window time.Duration, detail, raised, cleared string) {
		c := e.local[key]
		if !on {
			delete(e.local, key)
			return
		}
		if c == nil {
			c = &condition{}
			e.local[key] = c
		}
		switch {
		case !known:
			// No reading: neither a reason to raise nor proof that it ended.
			c.over = time.Time{}
		case over:
			c.under = 0
			if c.over.IsZero() {
				c.over = now
			}
			if !c.raised && now.Sub(c.over) >= window {
				c.raised, c.since, c.text = true, now, raised
				e.Audit(audit.AlertRaised, audit.Server, key, detail)
				c.told = e.say(&c.noticed, now, raised)
			}
		default:
			c.over = time.Time{}
			if c.raised {
				if c.under++; c.under >= Goods {
					c.raised, c.under = false, 0
					e.Audit(audit.AlertCleared, audit.Server, key, detail)
					if c.told {
						_ = e.Notify(title, cleared)
					}
					c.told = false
				}
			}
		}
	}
	s := e.settings
	pool := r.PoolName
	if pool == "" {
		pool = "A pool"
	}
	check("pool-space", s.PoolPercent != 0, r.PoolKnown, r.PoolPercent >= float64(s.PoolPercent), PoolWindow, "pool space",
		fmt.Sprintf("%s on %s is %.0f %% full (limit %d %%).", pool, host, r.PoolPercent, s.PoolPercent),
		fmt.Sprintf("%s on %s is below %d %% again.", pool, host, s.PoolPercent))
	check("cpu-temperature", s.CPUTemp != 0, r.TempKnown, r.Temp >= float64(s.CPUTemp), TempWindow, "cpu temperature",
		fmt.Sprintf("The CPU of %s has been at %.0f °C or more for %d minutes (limit %d °C).", host, r.Temp, int(TempWindow.Minutes()), s.CPUTemp),
		fmt.Sprintf("The CPU of %s is below %d °C again.", host, s.CPUTemp))
	check("memory", s.MemoryPercent != 0, r.MemoryKnown, r.Memory >= float64(s.MemoryPercent), MemoryWindow, "memory",
		fmt.Sprintf("Memory on %s has been %.0f %% in use or more for %d minutes (limit %d %%).", host, r.Memory, int(MemoryWindow.Minutes()), s.MemoryPercent),
		fmt.Sprintf("Memory in use on %s is below %d %% again.", host, s.MemoryPercent))
	check("pool-missing", s.PoolMissing, true, r.PoolMissing, MissingWindow, "pool missing",
		fmt.Sprintf("The selected pool of %s is not mounted.", host),
		fmt.Sprintf("The selected pool of %s is mounted again.", host))
	e.storageTick(now, host, r.Storage, check)
}

// Test sends one notice right away and records it, so an administrator can
// check that MOS delivers this plugin's notices.
func (e *Engine) Test() error {
	_, host := e.Self()
	err := e.Notify(title, "Test notification from "+host+". If you can read this, MOS delivers the notices of MOS NodeControl.")
	if err == nil {
		e.Audit(audit.AlertRaised, audit.Administrator, "test", "test notification")
	}
	return err
}

// View describes the settings and what is raised now.
func (e *Engine) View() View {
	e.mu.Lock()
	defer e.mu.Unlock()
	self, _ := e.Self()
	v := View{Settings: e.settings, Active: []Active{}, Problem: e.problem}
	if e.settings.Peers {
		v.Sender, v.Watching = e.sender(self, ""), len(e.peers)
	}
	for _, p := range e.peers {
		if p.state == "offline" {
			name := p.host
			if name == "" {
				name = "A paired server"
			}
			v.Active = append(v.Active, Active{"offline", p.host, p.since.UTC().Format(time.RFC3339), name + " is not answering."})
		}
	}
	for key, c := range e.local {
		if c.raised {
			v.Active = append(v.Active, Active{key, "", c.since.UTC().Format(time.RFC3339), c.text})
		}
	}
	sort.Slice(v.Active, func(i, j int) bool {
		if v.Active[i].Since != v.Active[j].Since {
			return v.Active[i].Since < v.Active[j].Since
		}
		return v.Active[i].Key+v.Active[i].Subject < v.Active[j].Key+v.Active[j].Subject
	})
	return v
}
