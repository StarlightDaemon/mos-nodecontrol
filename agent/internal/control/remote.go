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
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Remote maintenance (OL-057, D-069): a fixed list of actions a linked
// server can ask for, each off until an administrator on this server turns
// it on. No free text, no MOS system update.

const (
	RemoteFile = "remote-maintenance.json"
	PluginName = "nodecontrol"
	ticketLife = 60 * time.Second
	maxTickets = 16
	// ticketsEach is how many open tickets one linked server may hold, so
	// one cannot keep every other server's request out.
	ticketsEach = 2
	remoteWait  = 10 * time.Second
	// remoteQuick is how long the receiver waits for MOS's update check
	// before it answers; a slower check is made again before the update.
	// remoteSendLimit keeps the sender's wait inside the page's 9 seconds
	// (nodecontrol-ctl), so the sender always records the outcome itself.
	remoteQuick     = 4 * time.Second
	remoteSendLimit = 8 * time.Second
	remoteUpdate    = "update"
	remoteReboot    = "restart"
	remoteHalt      = "shutdown"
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
// the one action accepted here and not yet handed to MOS, and the one
// remote action this server is sending.
type remoteState struct {
	mu      sync.Mutex
	tickets map[string]ticket
	pending string
	sending sync.Mutex
	// act, wait, quick and sendLimit replace MOS's routes and the waits in
	// tests.
	act       func(context.Context, string) error
	wait      time.Duration
	quick     time.Duration
	sendLimit time.Duration
}

type ticket struct {
	node    string
	review  string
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
	mine := 0
	for k, t := range st.tickets {
		if now.After(t.expires) {
			delete(st.tickets, k)
		} else if t.node == actor {
			mine++
		}
	}
	if len(st.tickets) >= maxTickets || mine >= ticketsEach {
		st.mu.Unlock()
		write(w, nil, errors.New("too many open maintenance requests; try again in a minute"))
		return
	}
	st.tickets[id] = ticket{actor, callerReview(r.Context()), now.Add(ticketLife)}
	st.mu.Unlock()
	write(w, ticketAnswer{id}, nil)
}

func (s *Service) useTicket(actor, id, review string) bool {
	st := &s.remote
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.tickets[id]
	delete(st.tickets, id)
	return ok && t.node == actor && review != "" && t.review == review && time.Now().Before(t.expires)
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

// remoteThings names each action as a thing.
var remoteThings = map[string]string{remoteUpdate: "update of MOS NodeControl", remoteReboot: "restart", remoteHalt: "shutdown"}

// remoteNoun names an action with an article: "a restart", or with the,
// "the restart".
func remoteNoun(action string, the bool) string {
	noun := remoteThings[action]
	switch {
	case noun == "":
		return "an unknown action"
	case the:
		return "the " + noun
	case action == remoteUpdate:
		return "an " + noun
	}
	return "a " + noun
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
	if !s.useTicket(actor, q.Ticket, callerReview(r.Context())) {
		refuse("the request number is unknown, used or older than 60 seconds")
		return
	}
	if p := s.remotePending(); p != "" {
		refuse("this server accepted " + remoteNoun(p, false) + " a moment ago and has not started it yet")
		return
	}
	why, slow := s.remoteCheck(r.Context(), q, true)
	if why != "" {
		refuse(why)
		return
	}
	if r.Context().Err() != nil {
		// The sender stopped waiting: it records no answer, so nothing is done.
		refuse("the sending server stopped waiting for the answer")
		return
	}
	st := &s.remote
	st.mu.Lock()
	if st.pending != "" {
		p := st.pending
		st.mu.Unlock()
		refuse("this server accepted " + remoteNoun(p, false) + " a moment ago and has not started it yet")
		return
	}
	st.pending = q.Action
	st.mu.Unlock()
	detail := q.Action + " accepted"
	if q.Action == remoteUpdate {
		detail = "update to " + q.Version + " accepted"
	}
	s.audit(audit.RemoteReceived, audit.Peer, actor, detail)
	msg := "accepted; " + remoteNoun(q.Action, true) + " starts in 10 seconds if every check still passes then"
	if slow {
		msg = "accepted; MOS's update check is slow here, so it is made again before the update, which starts in 10 seconds at the earliest if the check offers " + q.Version + "; this server's activity record says what happened"
	}
	write(w, RemoteAnswer{Accepted: true, Message: msg}, nil)
	go s.remoteAct(context.WithoutCancel(r.Context()), actor, q)
}

// remotePending is the action accepted here and not yet handed to MOS.
func (s *Service) remotePending() string {
	s.remote.mu.Lock()
	defer s.remote.mu.Unlock()
	return s.remote.pending
}

// remoteSettings returns why this server's settings refuse the action now:
// not allowed from linked servers, or workload controls off.
func (s *Service) remoteSettings(ctx context.Context, action string) string {
	if !s.remoteAllowed().allows(action) {
		return "this server takes no " + remoteThings[action] + " from linked servers; an administrator allows it under Manage → This server → Maintenance from linked servers"
	}
	if s.Write == nil || !s.Write.Authorized(ctx) {
		return "workload controls are off on this server; MOS's own " + action + " needs them"
	}
	return ""
}

// remoteCheck returns why a remote action cannot run here, "" when it can.
// It is made when the request arrives and again right before MOS is asked.
// With quick, MOS's update check gets remoteQuick to answer; when it takes
// longer, slow is true and the update is checked again before it runs.
func (s *Service) remoteCheck(ctx context.Context, q RemoteRequest, quick bool) (why string, slow bool) {
	if why := s.remoteSettings(ctx, q.Action); why != "" {
		return why, false
	}
	if why := s.remoteBusy(ctx); why != "" {
		return why, false
	}
	if s.Federation == nil || s.Federation.Inventory == nil {
		return "the workload list could not be read", false
	}
	snap := s.Federation.Inventory.Read(ctx)
	if snap.Status != "ok" {
		return "the workload list could not be read", false
	}
	running := 0
	for _, w := range snap.Items {
		if strings.EqualFold(w.State, "running") {
			running++
		}
	}
	if running != q.Running {
		return fmt.Sprintf("%d workloads run here now, not %d as the sending page showed; reload it and check", running, q.Running), false
	}
	switch q.Action {
	case remoteReboot:
		v, err := mos.ReadRelease(s.Config.MOSReleasePath)
		if err != nil || !slices.Contains(mos.SupportedList(), v) {
			return "this server's MOS version is not one MOS NodeControl supports; it might not start again after a restart", false
		}
	case remoteUpdate:
		if !versionPattern.MatchString(q.Version) {
			return "no version named", false
		}
		check := ctx
		if quick {
			limit := s.remote.quick
			if limit == 0 {
				limit = remoteQuick
			}
			var cancel context.CancelFunc
			check, cancel = context.WithTimeout(ctx, limit)
			defer cancel()
		}
		list, err := s.Write.PluginUpdateCheck(check)
		if err != nil {
			if ctx.Err() != nil && quick {
				return "the sending server stopped waiting for the answer", false
			}
			if ctx.Err() != nil {
				return "MOS's update check did not answer in time", false
			}
			if quick && check.Err() != nil {
				return "", true
			}
			return "MOS's update check failed: " + err.Error(), false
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
				return fmt.Sprintf("MOS's update check offers %s, not %s (installed %s)", avail, q.Version, p.Installed), false
			}
			return "", false
		}
		return "MOS's update check does not list MOS NodeControl", false
	}
	return "", false
}

// mosBusy says whether MOS is backing up, restoring, snapshotting or copying
// any LXC container here, through its own command-line tool or its
// container list; "" when not. A list that cannot be read counts as busy.
func (s *Service) mosBusy(ctx context.Context) string {
	root := s.procRoot
	if root == "" {
		root = "/proc"
	}
	if name, op := inventory.AnyCLIOperation(root); op != "" {
		return fmt.Sprintf("MOS is running %s for container %s; try again when it has finished", op, name)
	}
	name, op, err := s.Write.AnyLXCOperation(ctx)
	if err != nil {
		return err.Error()
	}
	if op != "" {
		return fmt.Sprintf("MOS is running a %s of container %s; try again when it has finished", op, name)
	}
	return ""
}

// remoteBusy returns why this server is busy for a remote action, "" when
// it is not: a move stopped half way, a queued task, MOS working on a
// container, or a move or other workload change running here (every one
// holds runtimeMu, including a move to this server while it receives its
// data, which has no move record yet). These checks are quick, so they are
// made once more right before MOS is asked. The lock is tested first, so a
// running move refuses at once instead of waiting for its records, and
// last, after MOS's container list, so a move that starts while MOS
// answers is seen.
func (s *Service) remoteBusy(ctx context.Context) string {
	moving := func() bool {
		if !s.runtimeMu.TryLock() {
			return true
		}
		s.runtimeMu.Unlock()
		return false
	}
	const busy = "a move or another workload change is in progress here"
	if moving() {
		return busy
	}
	if why := s.remoteRecords(ctx); why != "" {
		return why
	}
	if moving() {
		return busy
	}
	return ""
}

func (s *Service) remoteRecords(ctx context.Context) string {
	profiles, err := s.profiles()
	if err != nil {
		return "the move records could not be read"
	}
	// A server with a profile that has never taken part in a move has no
	// ownership folder yet: create the empty folder as a move does (lab
	// finding F-1). A missing plugin folder still refuses (OL-062).
	if len(profiles) > 0 && s.ensureLedgerDir() != nil {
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
	return s.mosBusy(ctx)
}

// remoteAct waits 10 seconds, so the answer and the records get out, makes
// every check again (a move, a task or a MOS backup may have started, or the
// action been turned off), then calls MOS's own route.
func (s *Service) remoteAct(parent context.Context, actor string, q RemoteRequest) {
	action := q.Action
	defer func() {
		s.remote.mu.Lock()
		s.remote.pending = ""
		s.remote.mu.Unlock()
	}()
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
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	why, _ := s.remoteCheck(ctx, q, false)
	if why == "" {
		// MOS's update check can take long: a setting changed or anything
		// started while it ran is seen here, right before MOS is asked.
		why = s.remoteSettings(ctx, action)
	}
	if why == "" {
		why = s.remoteBusy(ctx)
	}
	if err := s.checkAccess(ctx, actor, "maintenance"); err != nil {
		why = err.Error()
	}
	if why != "" {
		s.audit(audit.RemoteReceived, audit.Server, actor, auditSafe(action+" not carried out: "+why))
		return
	}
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
	limit := s.remote.sendLimit
	if limit == 0 {
		limit = remoteSendLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var t ticketAnswer
	if err := s.rpc(ctx, node, "maintenance-ticket", struct{}{}, &t); err != nil {
		s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" not sent: "+err.Error()))
		if errors.Is(err, errOlderPeer) {
			return RemoteAnswer{}, err
		}
		return RemoteAnswer{}, fmt.Errorf("the server could not be asked (%v); it may run an older MOS NodeControl", err)
	}
	var a RemoteAnswer
	q := RemoteRequest{Action: action, Ticket: t.Ticket, Running: running}
	if action == remoteUpdate {
		q.Version = version
	}
	if err := s.rpc(ctx, node, "maintenance", q, &a); err != nil {
		if strings.HasPrefix(err.Error(), "peer refused") {
			// The server answered with a refusal: nothing is done there.
			s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" refused: "+err.Error()))
			return RemoteAnswer{}, err
		}
		// The request went out and no answer came back in time: the server
		// may have accepted it. Say so, rather than "not sent".
		s.audit(audit.RemoteSent, audit.Administrator, node, auditSafe(action+" sent, no answer: it may still be carried out"))
		return RemoteAnswer{}, fmt.Errorf("no answer from the server in time (%v); it may still %s: look at its activity record before sending again", err, remoteWord(action))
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
