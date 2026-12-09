package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Remote maintenance (OL-057, D-069): a fixed list of actions a linked
// server can ask for, each off until an administrator on this server turns
// it on. No free text, no MOS system update.

const (
	RemoteFile   = "remote-maintenance.json"
	PluginName   = "nodecontrol"
	ticketLife   = 60 * time.Second
	maxTickets   = 16
	remoteWait   = 10 * time.Second
	remoteUpdate = "update"
	remoteReboot = "restart"
	remoteHalt   = "shutdown"
)

var versionPattern = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,5}\.[0-9]{1,6}$`)

// RemoteAllowed says which remote actions this server takes.
type RemoteAllowed struct {
	Update   bool `json:"update"`
	Restart  bool `json:"restart"`
	Shutdown bool `json:"shutdown"`
}

func (a RemoteAllowed) allows(action string) bool {
	switch action {
	case remoteUpdate:
		return a.Update
	case remoteReboot:
		return a.Restart
	case remoteHalt:
		return a.Shutdown
	}
	return false
}

func (a RemoteAllowed) words() string {
	on := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	return "update " + on(a.Update) + ", restart " + on(a.Restart) + ", shutdown " + on(a.Shutdown)
}

type remoteFile struct {
	Version int           `json:"version"`
	Allowed RemoteAllowed `json:"allowed"`
}

// remoteAllowed reads the settings; all off when missing or damaged.
func (s *Service) remoteAllowed() RemoteAllowed {
	var f remoteFile
	if readJSON(filepath.Join(s.Config.StateDir, RemoteFile), 4<<10, &f) != nil {
		return RemoteAllowed{}
	}
	return f.Allowed
}

func (s *Service) saveRemote(a RemoteAllowed) error {
	tagsMu.Lock()
	defer tagsMu.Unlock()
	return writeJSON(s.Config.StateDir, RemoteFile, remoteFile{Version: 1, Allowed: a})
}

// ServeRemote answers GET /remote-maintenance on the local socket.
func (s *Service) ServeRemote(w http.ResponseWriter, _ *http.Request) {
	write(w, s.remoteAllowed(), nil)
}

// remoteState is the in-memory part: single-use tickets this server issued,
// and the one remote action this server is sending.
type remoteState struct {
	mu      sync.Mutex
	tickets map[string]ticket
	sending sync.Mutex
	// act and wait replace MOS's routes and the 10-second wait in tests.
	act  func(context.Context, string) error
	wait time.Duration
}

type ticket struct {
	node    string
	expires time.Time
}

type ticketAnswer struct {
	Ticket string `json:"ticket"`
}

// answerTicket issues a single-use number to a linked server, valid for 60
// seconds.
func (s *Service) answerTicket(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		write(w, nil, err)
		return
	}
	id := hex.EncodeToString(raw[:])
	now := time.Now()
	st := &s.remote
	st.mu.Lock()
	if st.tickets == nil {
		st.tickets = map[string]ticket{}
	}
	for k, t := range st.tickets {
		if now.After(t.expires) {
			delete(st.tickets, k)
		}
	}
	if len(st.tickets) >= maxTickets {
		st.mu.Unlock()
		write(w, nil, errors.New("too many open maintenance requests; try again in a minute"))
		return
	}
	st.tickets[id] = ticket{actor, now.Add(ticketLife)}
	st.mu.Unlock()
	write(w, ticketAnswer{id}, nil)
}

func (s *Service) useTicket(actor, id string) bool {
	st := &s.remote
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.tickets[id]
	delete(st.tickets, id)
	return ok && t.node == actor && time.Now().Before(t.expires)
}

// RemoteRequest is what a linked server sends: one named action.
type RemoteRequest struct {
	Action  string `json:"action"`
	Ticket  string `json:"ticket"`
	Version string `json:"version,omitempty"`
	Running int    `json:"running"`
}

// RemoteAnswer is the receiver's answer.
type RemoteAnswer struct {
	Accepted bool   `json:"accepted"`
	Message  string `json:"message"`
}

func remoteWord(action string) string {
	switch action {
	case remoteUpdate:
		return "update MOS NodeControl"
	case remoteReboot:
		return "restart the server"
	case remoteHalt:
		return "shut down the server"
	}
	return "unknown action"
}

// receiveRemote checks a remote action and, when every check passes,
// answers and acts 10 seconds later.
func (s *Service) receiveRemote(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var q RemoteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || (q.Action != remoteUpdate && q.Action != remoteReboot && q.Action != remoteHalt) || q.Running < 0 || q.Running > 100000 {
		http.Error(w, "invalid maintenance request", http.StatusBadRequest)
		return
	}
	refuse := func(why string) {
		s.audit(audit.RemoteReceived, audit.Peer, actor, auditSafe(q.Action+" refused: "+why))
		write(w, RemoteAnswer{Accepted: false, Message: why}, nil)
	}
	if !s.useTicket(actor, q.Ticket) {
		refuse("the request number is unknown, used or older than 60 seconds")
		return
	}
	if why := s.remoteCheck(r.Context(), q); why != "" {
		refuse(why)
		return
	}
	detail := q.Action + " accepted"
	if q.Action == remoteUpdate {
		detail = "update to " + q.Version + " accepted"
	}
	s.audit(audit.RemoteReceived, audit.Peer, actor, detail)
	write(w, RemoteAnswer{Accepted: true, Message: "accepted; " + remoteWord(q.Action) + " starts in 10 seconds"}, nil)
	go s.remoteAct(actor, q.Action)
}

// remoteCheck returns why a remote action cannot run here, "" when it can.
func (s *Service) remoteCheck(ctx context.Context, q RemoteRequest) string {
	if !s.remoteAllowed().allows(q.Action) {
		return remoteWord(q.Action) + " from linked servers is off on this server; an administrator turns it on under Manage → This server"
	}
	if s.Write == nil || !s.Write.Authorized(ctx) {
		return "workload controls are off on this server; MOS's own " + q.Action + " needs them"
	}
	profiles, err := s.profiles()
	if err != nil {
		return "the move records could not be read"
	}
	for _, p := range profiles {
		phase, _, _, err := s.ledger().Status(p.ID)
		if err != nil {
			return "the move records could not be read"
		}
		if phase != "" && phase != "owner" && !migration.TransferComplete(phase) {
			return "a move of " + p.Name + " is unfinished here"
		}
	}
	if s.Jobs != nil {
		busy, err := s.Jobs.Busy()
		if err != nil || busy {
			return "a task is queued or running here"
		}
	}
	if s.Federation == nil || s.Federation.Inventory == nil {
		return "the workload list could not be read"
	}
	snap := s.Federation.Inventory.Read(ctx)
	if snap.Status != "ok" {
		return "the workload list could not be read"
	}
	running := 0
	for _, w := range snap.Items {
		if strings.EqualFold(w.State, "running") {
			running++
		}
	}
	if running != q.Running {
		return fmt.Sprintf("%d workloads run here now, not %d as the sending page showed; reload it and check", running, q.Running)
	}
	switch q.Action {
	case remoteReboot:
		v, err := mos.ReadRelease(s.Config.MOSReleasePath)
		if err != nil || !slices.Contains(mos.SupportedList(), v) {
			return "this server's MOS version is not one MOS NodeControl supports; it might not start again after a restart"
		}
	case remoteUpdate:
		if !versionPattern.MatchString(q.Version) {
			return "no version named"
		}
		list, err := s.Write.PluginUpdateCheck(ctx)
		if err != nil {
			return "MOS's update check failed: " + err.Error()
		}
		for _, p := range list {
			if p.Plugin != PluginName {
				continue
			}
			if p.Available == nil || *p.Available != q.Version || p.Installed == q.Version {
				avail := "none"
				if p.Available != nil {
					avail = *p.Available
				}
				return fmt.Sprintf("MOS's update check offers %s, not %s (installed %s)", avail, q.Version, p.Installed)
			}
			return ""
		}
		return "MOS's update check does not list MOS NodeControl"
	}
	return ""
}

// remoteAct waits 10 seconds, so the answer and the records get out, then
// calls MOS's own route.
func (s *Service) remoteAct(actor, action string) {
	wait, act := s.remote.wait, s.remote.act
	if wait == 0 {
		wait = remoteWait
	}
	if act == nil {
		act = func(ctx context.Context, action string) error {
			switch action {
			case remoteUpdate:
				return s.Write.PluginUpdate(ctx, PluginName)
			case remoteReboot:
				return s.Write.Power(ctx, "reboot")
			default:
				return s.Write.Power(ctx, "shutdown")
			}
		}
	}
	time.Sleep(wait)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := act(ctx, action); err != nil {
		s.audit(audit.RemoteReceived, audit.Server, actor, auditSafe(action+" failed: "+err.Error()))
		return
	}
	s.audit(audit.RemoteReceived, audit.Server, actor, action+" handed to MOS")
}

// sendRemote is the sealed administrator action: one action to one linked
// server, after a fresh ticket from it.
func (s *Service) sendRemote(ctx context.Context, node, action, version string, running int) (RemoteAnswer, error) {
	if action != remoteUpdate && action != remoteReboot && action != remoteHalt {
		return RemoteAnswer{}, errors.New("unknown remote action")
	}
	if action == remoteUpdate && !versionPattern.MatchString(version) {
		return RemoteAnswer{}, errors.New("name the version to update to")
	}
	if !s.remote.sending.TryLock() {
		return RemoteAnswer{}, errors.New("another remote action is being sent; wait for its answer")
	}
	defer s.remote.sending.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var t ticketAnswer
	if err := s.rpc(ctx, node, "maintenance-ticket", struct{}{}, &t); err != nil {
		s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" not sent: "+err.Error()))
		return RemoteAnswer{}, fmt.Errorf("the server could not be asked (%v); it may run an older MOS NodeControl", err)
	}
	var a RemoteAnswer
	q := RemoteRequest{Action: action, Ticket: t.Ticket, Running: running}
	if action == remoteUpdate {
		q.Version = version
	}
	if err := s.rpc(ctx, node, "maintenance", q, &a); err != nil {
		s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" not sent: "+err.Error()))
		return RemoteAnswer{}, err
	}
	outcome := "refused: " + a.Message
	if a.Accepted {
		outcome = "accepted"
	}
	s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" "+outcome))
	return a, nil
}

// auditSafe keeps a detail within the activity record's characters and
// length: anything else becomes a space.
func auditSafe(v string) string {
	b := []rune{}
	for _, r := range v {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(" ._:,/+-", r)
		if !ok {
			r = ' '
		}
		if r == ' ' && (len(b) == 0 || b[len(b)-1] == ' ') {
			continue
		}
		b = append(b, r)
	}
	return shortDetail(strings.TrimSpace(string(b)))
}
