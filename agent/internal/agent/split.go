package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
)

// networkSpec is everything the network process is told when it starts.
type networkSpec struct {
	Dir                 string `json:"dir"`
	PeerListen          string `json:"peer_listen,omitempty"`
	LAN                 bool   `json:"lan"`
	Discovery           bool   `json:"discovery"`
	AcceptIntroductions bool   `json:"accept_introductions"`
	LongCode            bool   `json:"long_code,omitempty"`
}

// netProcess is a started network process.
type netProcess interface {
	Wait() error
	Kill()
}

// launcher starts a network process. It takes over helper and serve, the
// process's ends of the two channels.
type launcher func(ctx context.Context, spec networkSpec, owner *privsep.Owner, helper, serve *os.File, logLine func(string)) (netProcess, error)

type osProcess struct{ cmd *exec.Cmd }

func (p osProcess) Wait() error { return p.cmd.Wait() }
func (p osProcess) Kill()       { _ = p.cmd.Process.Kill() }

// spawnNetwork starts the real network process (privsep.Command).
func spawnNetwork(_ context.Context, spec networkSpec, owner *privsep.Owner, helper, serve *os.File, logLine func(string)) (netProcess, error) {
	defer helper.Close()
	defer serve.Close()
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := privsep.Command(string(raw), owner, helper, serve, pw)
	err = cmd.Start()
	pw.Close()
	if err != nil {
		pr.Close()
		return nil, err
	}
	go func() {
		defer pr.Close()
		lines := bufio.NewScanner(pr)
		lines.Buffer(make([]byte, 4096), 4096)
		for lines.Scan() {
			logLine(lines.Text())
		}
		// An over-long line ends the scan; drain so the process never blocks.
		_, _ = io.Copy(io.Discard, pr)
	}()
	return osProcess{cmd}, nil
}

// splitNetwork is the main process's handle on the network process: it
// starts it, answers its helper requests, restarts it when it dies, and
// passes on what the local socket and the task worker need from it.
type splitNetwork struct {
	cfg    *config.Config
	log    *slog.Logger
	helper *privsep.Helper
	owner  *privsep.Owner
	launch launcher
	note   string // why the user was not changed, or ""
	audit  func(kind, actor, subject, detail string)

	mu      sync.Mutex
	client  *http.Client // nil while no network process is running
	state   string
	found   federation.DiscoveryStatus
	foundAt time.Time
	done    chan struct{}
	// confinement is what the network process last reported about its
	// filesystem confinement (OL-063): "landlock ABI <n>" or "none: <why>".
	confinement string
}

var errNetworkDown = errors.New("The network part of the agent is restarting. Try again in a moment.")

func newSplitNetwork(cfg *config.Config, opts Options, log *slog.Logger, collector *health.Collector, overview *federation.Overview, notify func(title, message string), alerting func() bool) *splitNetwork {
	s := &splitNetwork{cfg: cfg, log: log, launch: opts.launch, state: "not started"}
	if s.launch == nil {
		s.launch = spawnNetwork
	}
	if os.Geteuid() == 0 {
		s.owner = &privsep.Owner{UID: int(cfg.PrivsepUser), GID: int(cfg.PrivsepUser)}
		if u, err := user.LookupId(strconv.FormatUint(uint64(cfg.PrivsepUser), 10)); err == nil {
			s.note = fmt.Sprintf("The network process runs as user %d, which on this server is the account %q. Choose an unused number with \"privsepUser\" in the plugin settings.", cfg.PrivsepUser, u.Username)
		}
	}
	s.helper = &privsep.Helper{
		StateDir: cfg.StateDir, MirrorDir: cfg.NetDir(), Owner: s.owner, AcceptIntroductions: cfg.AcceptIntroductions,
		Facts: func() privsep.Facts {
			r := collector.Report()
			f := privsep.Facts{Hostname: r.Hostname, Status: r.Status, PluginVersion: r.PluginVersion, MOSVersion: r.MOSVersion, Alerts: alerting()}
			if r.NodeID != nil {
				f.NodeID = *r.NodeID
			}
			return f
		},
		Node: overview.LocalNode, Metrics: overview.LocalMetrics, Notify: notify,
		Assigned: func() ([]string, error) { return overview.Net.Endpoints() },
	}
	return s
}

func (s *splitNetwork) set(state string, client *http.Client) {
	s.mu.Lock()
	s.state, s.client = state, client
	s.mu.Unlock()
}

func (s *splitNetwork) current() *http.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// Begin starts the network process and keeps it running until ctx ends.
func (s *splitNetwork) Begin(ctx context.Context) {
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		backoff := time.Second
		for ctx.Err() == nil {
			began := time.Now()
			err := s.once(ctx)
			s.set("restarting", nil)
			if ctx.Err() != nil {
				return
			}
			if time.Since(began) >= time.Minute {
				backoff = time.Second
			}
			s.log.Warn("network process stopped; starting it again", "err", fmt.Sprint(err), "after", backoff.String())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(time.Minute, 2*backoff)
		}
	}()
}

// once runs one network process from start to exit.
func (s *splitNetwork) once(ctx context.Context) error {
	if err := privsep.PrepareMirror(s.helper.MirrorDir, s.owner); err != nil {
		return fmt.Errorf("working folder: %w", err)
	}
	if err := s.helper.Seed(); err != nil {
		return fmt.Errorf("working folder: %w", err)
	}
	// Two channels: the network process dials the helper; this process dials
	// the network process.
	helperDial, helperAccept, err := privsep.NewPair()
	if err != nil {
		return err
	}
	netDial, netAccept, err := privsep.NewPair()
	if err != nil {
		helperDial.Close()
		helperAccept.Close()
		return err
	}
	helperLink, err := privsep.NewLink(helperAccept)
	if err != nil {
		helperDial.Close()
		netDial.Close()
		netAccept.Close()
		return err
	}
	defer helperLink.Close()
	netLink, err := privsep.NewLink(netDial)
	if err != nil {
		helperDial.Close()
		netAccept.Close()
		return err
	}
	defer netLink.Close()
	spec := networkSpec{Dir: s.helper.MirrorDir, PeerListen: s.cfg.PeerListen, LAN: s.cfg.LAN, Discovery: s.cfg.Discovery, AcceptIntroductions: s.cfg.AcceptIntroductions, LongCode: s.cfg.LongPairingCode}
	proc, err := s.launch(ctx, spec, s.owner, helperDial, netAccept, func(line string) {
		if words, ok := privsep.ValidConfinement(line); ok {
			s.mu.Lock()
			s.confinement = words
			s.mu.Unlock()
		}
		s.log.Info("network process: " + line)
	})
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	srv := s.helper.Server()
	defer srv.Close()
	go func() { _ = srv.Serve(helperLink) }()
	state := "running"
	switch {
	case s.owner != nil:
		state = fmt.Sprintf("running as user %d", s.owner.UID)
	case os.Geteuid() != 0:
		state = "running (user not changed: the agent was not started as root)"
	}
	s.set(state, netLink.Client())
	s.log.Info("network process started", "state", state)
	exited := make(chan error, 1)
	go func() { exited <- proc.Wait() }()
	select {
	case err = <-exited:
	case <-ctx.Done():
		// Closing the channel is the orderly stop: the process ends itself.
		s.set("stopping", nil)
		netLink.Close()
		select {
		case err = <-exited:
		case <-time.After(3 * time.Second):
			proc.Kill()
			err = <-exited
		}
	}
	return err
}

// Start is called when the node has its identity: the network process looks
// again at once rather than at its next check.
func (s *splitNetwork) Start(context.Context) { s.Reload() }

func (s *splitNetwork) Stop() {
	if s.done != nil {
		<-s.done
	}
}

// call sends one request to the network process.
func (s *splitNetwork) call(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, error) {
	client := s.current()
	if client == nil {
		return nil, errNetworkDown
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://network"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errNetworkDown
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, errNetworkDown
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(out)))
	}
	return out, nil
}

// observeMargin is the time kept back for the network process's answer to
// arrive; minObserve is the least it is given.
const (
	observeMargin = 250 * time.Millisecond
	minObserve    = 100 * time.Millisecond
)

// Reload refreshes the network process's copies of the registry, the address
// and the lock, then has it follow them.
func (s *splitNetwork) Reload() {
	if err := s.helper.Refresh(); err != nil {
		s.log.Warn("network process working folder not updated", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.call(ctx, http.MethodPost, "/peers/reload", nil, 64)
}

func (s *splitNetwork) Observe(ctx context.Context) ([]federation.Observation, error) {
	path := "/observe"
	if deadline, ok := ctx.Deadline(); ok {
		// The network process answers with what it has a little before this
		// process stops waiting, so one server that does not answer leaves
		// the others reported (CANDFIX round 3, R-03).
		within := max(time.Until(deadline)-observeMargin, minObserve)
		path += "?within=" + strconv.FormatInt(within.Milliseconds(), 10)
	}
	raw, err := s.call(ctx, http.MethodGet, path, nil, 16<<20)
	if err != nil {
		return nil, err
	}
	var out []federation.Observation
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("invalid answer from the network process")
	}
	return out, nil
}

func (s *splitNetwork) Ping(ctx context.Context) ([]federation.Liveness, error) {
	raw, err := s.call(ctx, http.MethodGet, "/ping", nil, 1<<20)
	if err != nil {
		return nil, err
	}
	var out []federation.Liveness
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("invalid answer from the network process")
	}
	return out, nil
}

// DiscoveryStatus is asked for by every local status query, so one answer is
// reused for two seconds.
func (s *splitNetwork) DiscoveryStatus() federation.DiscoveryStatus {
	s.mu.Lock()
	if time.Since(s.foundAt) < 2*time.Second {
		defer s.mu.Unlock()
		return s.found
	}
	s.mu.Unlock()
	found := federation.DiscoveryStatus{State: "unavailable"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if raw, err := s.call(ctx, http.MethodGet, "/status", nil, 4096); err == nil {
		_ = json.Unmarshal(raw, &found)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.found, s.foundAt = found, time.Now()
	return found
}

// Confinement is the network process's last report about its filesystem
// confinement, or "" before it reported.
func (s *splitNetwork) Confinement() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.confinement
}

func (s *splitNetwork) Describe() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	warning := s.note
	if s.client == nil && s.state == "restarting" {
		warning = "The network part of the agent stopped and is being started again. Other servers see this one as offline meanwhile. The agent log says why."
	}
	return s.state, warning
}

// proxy passes a read-only page request on to the network process.
func (s *splitNetwork) proxy(w http.ResponseWriter, r *http.Request) {
	client := s.current()
	if client == nil {
		http.Error(w, errNetworkDown.Error(), http.StatusServiceUnavailable)
		return
	}
	p := httputil.ReverseProxy{
		Transport:     client.Transport,
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", "network", "network"
			p.Out.Header = http.Header{}
			if v := p.In.Header.Get("Content-Type"); v != "" {
				p.Out.Header.Set("Content-Type", v)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, errNetworkDown.Error(), http.StatusServiceUnavailable)
		},
	}
	p.ServeHTTP(w, r)
}

func (s *splitNetwork) Routes(m *http.ServeMux, ready func() error) {
	for _, route := range []string{"GET /federation", "GET /metrics/{scope}", "GET /metrics/{scope}/{id}", "GET /discovery", "GET /discovery/servers", "POST /discovery/query", "GET /pairing", "GET /activity/{scope}", "GET /storage/{scope}"} {
		m.HandleFunc(route, s.proxy)
	}
	m.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) {
		req, err := readPairRequest(w, r)
		if err == nil {
			err = ready()
		}
		var out any
		if err == nil {
			out, err = s.Pair(r.Context(), req)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}

// Pair implements control.Remote. The pairing lock is the administrator's
// and is kept by this process. It writes the authoritative lock or timed
// permit first. A failed unlock cannot ask the child to advertise early.
func (s *splitNetwork) Pair(ctx context.Context, req federation.PairAction) (any, error) {
	body, _ := json.Marshal(req)
	forward := func() (any, error) {
		raw, err := s.call(ctx, http.MethodPost, "/pair", body, 4<<20)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(raw), nil
	}
	switch req.Action {
	case "lock":
		if err := s.helper.SetLock(true); err != nil {
			return nil, errors.New("Pairing could not be locked: this server's storage is not writable.")
		}
		s.record(audit.PairingLocked)
		if out, err := forward(); err == nil || !errors.Is(err, errNetworkDown) {
			return out, err
		}
		return true, nil // locked here; the network process starts locked
	case "unlock":
		// The automatic lock counts its period from here. This is saved
		// before the marker goes, so that the look for a due lock never
		// sees "unlocked" together with the old, finished period.
		if err := federation.AutoLockUnlocked(s.cfg.StateDir, time.Now()); err != nil {
			return nil, errors.New("Pairing could not be unlocked: the automatic pairing lock setting cannot be updated (" + err.Error() + ").")
		}
		if err := s.helper.SetLock(false); err != nil {
			return nil, errors.New("Pairing could not be unlocked: the temporary pairing permission cannot be saved on this server's storage.")
		}
		s.record(audit.PairingUnlocked)
		// The helper already mirrored the fixed deadline. Notify the child
		// for an immediate announcement. A restarted child reads it on start.
		_, _ = forward()
		return true, nil
	case "cancel", "decline":
		out, err := forward()
		if err != nil && (errors.Is(err, errNetworkDown) || err.Error() == federation.ErrPairingStorage.Error()) {
			s.helper.InterruptPairing()
			return nil, federation.ErrPairingStorage
		}
		return out, err
	case "request", "all", "selected", "approve", "scan":
		return forward()
	}
	return nil, errors.New("unknown pairing action")
}

// AutoLock implements network: the automatic lock, written by this process
// like the administrator's and recorded as done by the server. The network
// process is then told to close its waiting requests, as for any lock.
func (s *splitNetwork) AutoLock(ctx context.Context) error {
	if err := s.helper.SetLock(true); err != nil {
		return err
	}
	if s.audit != nil {
		s.audit(audit.PairingLocked, audit.Server, "", "automatic")
	}
	body, _ := json.Marshal(federation.PairAction{Action: "lock"})
	if _, err := s.call(ctx, http.MethodPost, "/pair", body, 4<<20); err != nil && !errors.Is(err, errNetworkDown) {
		return nil // locked here, which is what counts; the network process reads the marker
	}
	return nil
}

// Client implements control.Remote: requests to an enrolled server travel
// through the network process, which holds the connection.
func (s *splitNetwork) Client(node string) (*http.Client, string, error) {
	peers, err := federation.Peers(s.cfg.StateDir)
	if err != nil {
		return nil, "", err
	}
	for _, p := range peers {
		if p.NodeID == node {
			client := s.current()
			if client == nil {
				return nil, "", errNetworkDown
			}
			return client, "http://network/peer/" + node + "/", nil
		}
	}
	return nil, "", errors.New("node is not enrolled")
}

// record writes a lock change to the activity record. The main process
// keeps the lock, so it also keeps the record of it.
func (s *splitNetwork) record(kind string) {
	if s.audit != nil {
		s.audit(kind, audit.Administrator, "", "")
	}
}
