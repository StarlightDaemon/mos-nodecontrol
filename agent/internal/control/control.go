// Package control routes explicit administrator operations to their owning node.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/dockercheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmcheck"
	"github.com/google/uuid"
)

// Only the root process may bind a queued request to a permission decision.
// Neither peer nor desktop request decoders accept this local field.
type queuedCommand struct {
	Command
	AccessReview string `json:"access_review,omitempty"`
}

type Command struct {
	ReviewID string `json:"review_id,omitempty"`
	// Filled by the source after it checks the review. A caller cannot set it.
	review      *planProof
	Transaction string `json:"transaction,omitempty"`
	RequestedBy string `json:"requested_by,omitempty"`
	TargetName  string `json:"destination_name,omitempty"`
	DataRoot    string `json:"bind_directory,omitempty"`
	Memory      uint64 `json:"memory_mib,omitempty"`
	Archive     uint64 `json:"archive_mib,omitempty"`
	Expanded    uint64 `json:"expanded_mib,omitempty"`
	Node        string `json:"node"`
	Operation   string `json:"operation"`
	Kind        string `json:"kind,omitempty"`
	Name        string `json:"name,omitempty"`
	Destination string `json:"destination,omitempty"`
	Workload    string `json:"workload,omitempty"`
	Key         string `json:"request_id,omitempty"`
}
type Service struct {
	protection poolReview
	// LogDestination identifies the current local log folder, including
	// fallback to a location outside the configured pool.
	LogDestination func() (string, bool)

	copies      archiveWatch
	host        hostPreparation
	returns     returnBook
	approvals   adminReviews
	disconnects localReviews
	vm          vmcheck.Probe
	vmGate      sync.Mutex
	StoppedVM   *StoppedPlatform
	liveVM      *livePlatform
	vmOrders    vmOrderBook
	vmWire      vmRelay
	dockerCheck dockercheck.Probe
	dockerGate  sync.Mutex
	reviews     moveReviews
	Config      *config.Config
	Federation  *federation.Overview
	Write       *inventory.Adapter
	Jobs        *tasks.Service
	// remote holds remote-maintenance tickets and the one action being sent (D-069).
	remote remoteState
	wakes  wakeBook
	// deploys is the Compose deploy being sent, or the last one (D-073).
	deploys deployState
	// terminal spaces commands from each sender (D-074); Storage and
	// Activity feed its disks and log commands, set by the agent.
	terminal terminalGate
	Storage  func() storage.Answer
	Activity func(limit int) []audit.Entry
	// Wake asks the network side to send one magic packet on the cluster
	// interface; Away observes every linked server once and says how long
	// each has not answered (0 while it answers; a server missing from the
	// map cannot be told). Both set by the agent (D-071; AwayFrom).
	Wake   func(ctx context.Context, mac string) error
	Away   func(ctx context.Context) (map[string]time.Duration, error)
	NodeID func() string
	// Serialize changes to local workload discovery, maintenance and activation.
	clientFor func(string) (*http.Client, string, error)
	native    func(runtimeAdapter, string, migration.Grant, any) error
	lxcState  func(context.Context, string) (string, error)
	// helper, in tests, replaces only the run of runtime.py: every check
	// before it and the copy of the decision program after it still run.
	helper func(op string, input []byte, files []*os.File) ([]byte, error)
	// gateProgram replaces migration.InstalledProgram as the program kept
	// beside the start checks (tests).
	gateProgram string
	// unlinkReceived replaces the deletion of a received archive (tests).
	unlinkReceived func(dir int, name string) error
	// Log, when set, takes warnings that change nothing else, such as a
	// received archive that could not be deleted.
	Log *slog.Logger
	// procRoot replaces /proc when looking for MOS's command-line tool (tests).
	procRoot     string
	runtimeMu    sync.Mutex
	browser      browserSession
	desktop      challenges
	ReloadPeers  func()
	ReloadConfig func()
	// Audit, when set, adds an entry to the activity record (package audit).
	Audit func(kind, actor, subject, detail string)
	// SaveAlerts stores new notification settings and puts them to use;
	// TestAlert sends one test notification (package alerts).
	SaveAlerts func(alerts.Settings) error
	TestAlert  func() error
	// Network, when set, does what needs the LAN in the unprivileged network
	// process: reaching another server and the pairing actions
	// (docs/PRIVSEP.md). Nil means this process does both itself.
	Network Remote
	// plan replaces what move plans read from the system (tests only).
	plan *planHooks
}

// Remote is the main process's view of the network process.
type Remote interface {
	// Client returns how to send control requests to an enrolled server.
	Client(node string) (*http.Client, string, error)
	// Pair carries out one pairing or discovery action chosen by the
	// administrator. The selected targets must survive the process boundary.
	Pair(ctx context.Context, req federation.PairAction) (any, error)
}

func id(s string) bool { u, e := uuid.Parse(s); return e == nil && u != uuid.Nil && u.String() == s }

// Ready reports whether this node may change its cluster state.
func (s *Service) Ready() error { return s.ready() }

func (s *Service) ready() error {
	state := filepath.Clean(s.Config.StateDir)
	if state == "/boot/optional/plugins" || inside(state, "/boot/optional/plugins") {
		return errors.New("control state must survive plugin removal")
	}
	v, e := mos.ReadRelease(s.Config.MOSReleasePath)
	if e != nil || !mos.Compatible(v) || !id(s.NodeID()) {
		return errors.New("supported MOS and node identity required")
	}
	if p := s.Config.StatePoolRoot(); p != "" {
		ok, e := mos.IsMountPoint(s.Config.MountInfoPath, p)
		if e != nil || !ok {
			return errors.New("identity pool unavailable")
		}
	}
	return nil
}
func (s *Service) maintenance() (bool, error) {
	_, err := os.Lstat(filepath.Join(s.Config.StateDir, "maintenance"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func syncDir(dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func (s *Service) setMaintenance(on bool) error {
	path := filepath.Join(s.Config.StateDir, "maintenance")
	if on {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e == nil {
			e = f.Close()
		}
		if e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(s.Config.StateDir)
}
func decode(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("invalid request fields")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data")
	}
	return nil
}
func (s *Service) client(node string) (*http.Client, string, error) {
	if s.clientFor != nil {
		return s.clientFor(node)
	}
	if s.Network != nil {
		return s.Network.Client(node)
	}
	return s.Federation.Client(node)
}

// Reject even a partial VM request with the workload discriminator lost.
// Container routes never negotiate either VM field with a peer.
func vmGrant(g migration.Grant) bool { return g.VM || g.ProtectedVM }

func (s *Service) rpc(ctx context.Context, node, path string, in, out any) error {
	// The VM coordinator only exchanges opaque order references. Never
	// send a VM grant to a container peer.
	switch v := in.(type) {
	case migration.Grant:
		if vmGrant(v) {
			return migration.ErrAuthority
		}
	case *migration.Grant:
		if v == nil || vmGrant(*v) {
			return migration.ErrAuthority
		}
	case offer:
		if vmGrant(v.Grant) {
			return migration.ErrAuthority
		}
	case *offer:
		if v == nil || vmGrant(v.Grant) {
			return migration.ErrAuthority
		}
	}
	path = networkPath(path, in)
	c, base, err := s.client(node)
	if err != nil {
		return err
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	// Signed by this root process; the answer must be signed by the other
	// server's root process (D-041). The network process only carries both.
	nonce, err := s.signRequest(req, node, path, b)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return errors.New("peer connection interrupted; check task history")
	}
	defer resp.Body.Close()
	if path == "plan-facts" && resp.StatusCode == http.StatusNotFound {
		return errOldPlanner
	}
	if path == "plan-placement" && resp.StatusCode == http.StatusNotFound {
		return errors.New("update the destination before planning an evacuation")
	}
	if (newerRequest[path] || strings.HasPrefix(path, "network-") || strings.HasPrefix(path, "protected-")) && resp.StatusCode != 200 {
		// 0.9.20 and older pass a request they do not know to the move
		// handler: 404, or 409 "local write authority locked" when their
		// workload controls are off.
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if resp.StatusCode == http.StatusNotFound || (resp.StatusCode == http.StatusConflict && strings.TrimSpace(string(msg)) == "local write authority locked") {
			return errOlderPeer
		}
		return answerError(node, resp.StatusCode, string(msg))
	}
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return answerError(node, resp.StatusCode, string(msg))
	}
	limit := maxAnswer
	if path == "vm-ready" {
		limit = vmHelloLimit
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil || len(answer) > limit {
		return errors.New("peer connection interrupted; check task history")
	}
	if err := s.checkAnswer(node, "POST", path, nonce, b, resp.StatusCode, resp.Header.Get(AnswerHeader), answer); err != nil {
		return err
	}
	if path == "vm-host" {
		return decodeVMHost(answer, out)
	}
	if path == "vm-ready" {
		return decodeVMReady(answer, in, out)
	}
	if placement, ok := out.(*evacuationCapacity); ok {
		return decodeEvacuationCapacity(answer, placement)
	}
	switch out.(type) {
	case *tagsAnswer, *planFacts:
		// One signed answer must provide one unambiguous tag list.
		// Preserve the existing compatibility with new plan fields.
		if !jsoncheck.UniqueKeys(answer) {
			return errors.New("cannot verify the destination's placement answer")
		}
	}
	return json.NewDecoder(bytes.NewReader(answer)).Decode(out)
}

// newerRequest lists the requests added after 0.9.20; errOlderPeer is what
// the sender says when the other server does not know one.
var newerRequest = map[string]bool{"maintenance-ticket": true, "maintenance": true, "terminal": true, "deploy": true, "tags": true, "links": true, "removal-notice": true, "vm-host": true}

var errOlderPeer = errors.New("that server runs an older MOS NodeControl that does not know this request; update it first")

// answerError is the error for an answer that is not 200. A server error
// (5xx) is not the other server's refusal: it comes from a process on the
// way (a network process whose connection broke after the request went out,
// a server that could not sign its answer), and the request may have been
// taken. It must not read as "refused", which says nothing was done there.
func answerError(node string, status int, msg string) error {
	if status >= 500 {
		if msg = strings.TrimSpace(msg); msg != "" {
			msg = ": " + msg
		}
		return fmt.Errorf("no answer from the other server that can be relied on (HTTP %d%s)", status, msg)
	}
	return peerRefusal(node, msg)
}

// peerRefusal is the error for a refusal another server answered with. A
// server whose workload controls are locked answers every move request with
// one of two fixed texts; the sender names that server and says what to do
// there instead of repeating the text (OL-082 note 1). The page shows the
// server's name in place of its ID.
func peerRefusal(node, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "local write authority locked" || msg == "write access locked" {
		return peerLocked{node}
	}
	return fmt.Errorf("peer refused: %s", msg)
}

// peerLocked says that the server named has its workload controls locked.
type peerLocked struct{ node string }

func (e peerLocked) Error() string {
	return "peer refused: workload controls are locked on " + e.node + " (open the MOS NodeControl page of that server as an administrator; if it still says locked, choose Enable workload controls there; then try again)"
}

func write(w http.ResponseWriter, v any, err error) {
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func (s *Service) Local(w http.ResponseWriter, r *http.Request) {
	s.command("local-console", true, w, r)
}
func (s *Service) Peer(actor string, w http.ResponseWriter, r *http.Request) {
	if err := s.ready(); err != nil {
		write(w, nil, err)
		return
	}
	// A request in a paired server's name is checked here, in the root
	// process, before anything looks at it (D-041).
	path := strings.TrimPrefix(r.URL.Path, "/v1/control/")
	sig, body, err := s.admit(actor, path, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if sig != nil && r.Method != http.MethodGet {
		answer := &signedAnswer{ResponseWriter: w, s: s, to: actor, method: r.Method, path: path, nonce: sig.nonce, request: body}
		// The answer is signed and sent when the handler is done; if the
		// handler fails outright, nothing is sent in its place.
		defer func() {
			if p := recover(); p != nil {
				panic(p)
			}
			answer.finish()
		}()
		w = answer
	}
	if sig == nil && path != "command" {
		http.Error(w, "a signed control request is required", http.StatusForbidden)
		return
	}
	access, err := s.requireAccess(actor, path)
	if err != nil {
		s.refused(actor, "link permission required")
		write(w, nil, err)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), callerAccessKey{}, access))
	switch r.URL.Path {
	case "/v1/control/disconnect-check", "/v1/control/disconnect":
		s.disconnectPeer(w, r, path, access)
	case "/v1/control/command":
		s.command(actor, false, w, r)
	case "/v1/control/maintenance-ticket":
		s.answerTicket(actor, w, r)
	case "/v1/control/maintenance":
		s.receiveRemote(actor, w, r)
	case "/v1/control/terminal":
		s.receiveTerminal(actor, w, r)
	case "/v1/control/vm-host":
		s.vmHost(actor, w, r)
	case "/v1/control/vm-order":
		s.vmOrderPeer(actor, w, r)
	case "/v1/control/deploy":
		s.receiveDeploy(actor, w, r)
	case "/v1/control/tags":
		s.answerTags(w, r)
	case "/v1/control/links":
		s.answerLinks(actor, w, r)
	case "/v1/control/removal-notice":
		s.receiveRemoval(actor, w, r)
	default:
		if path == "vm-ready" || strings.HasPrefix(path, vmWirePrefix) {
			s.vmRelayPeer(actor, path, body, w, r)
			return
		}
		s.transfer(actor, w, r)
	}
}
func (s *Service) command(actor string, local bool, w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST required", 405)
		return
	}
	var q Command
	if err := decode(http.MaxBytesReader(w, r.Body, 16384), &q); err != nil {
		write(w, nil, err)
		return
	}
	if err := s.ready(); err != nil {
		write(w, nil, err)
		return
	}
	if local {
		q.RequestedBy = actor
	} else if len(q.RequestedBy) > 180 || strings.ContainsAny(q.RequestedBy, "\r\n\t") {
		write(w, nil, errors.New("invalid requesting identity"))
		return
	}
	if q.Node == "local" && local {
		q.Node = s.NodeID()
	}
	if !id(q.Node) {
		write(w, nil, errors.New("invalid node"))
		return
	}
	read := slices.Contains([]string{"status", "history", "detail"}, q.Operation)
	var accessReview string
	if !local && q.Operation != "status" && r.Header.Get(SignatureHeader) == "" {
		http.Error(w, "a signed workload request is required", http.StatusForbidden)
		return
	}
	if !local && !read {
		a, ok := r.Context().Value(callerAccessKey{}).(federation.LinkAccess)
		if !ok || a.NodeID != actor {
			http.Error(w, "a signed workload request is required", http.StatusForbidden)
			return
		}
		if err := s.checkAccess(r.Context(), actor, "workload"); err != nil {
			write(w, nil, err)
			return
		}
		accessReview = a.Review
	}
	if !read && !s.Write.Authorized(r.Context()) {
		write(w, nil, errors.New("administrator control is locked on this server"))
		return
	}
	if q.Node != s.NodeID() {
		if !local {
			write(w, nil, errors.New("peer forwarding prohibited"))
			return
		}
		var result json.RawMessage
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		err := s.rpc(ctx, q.Node, "command", q, &result)
		write(w, result, err)
		if !read {
			// Say here which server was asked, and whether it took the
			// request; the task and its steps are in that server's record.
			who, outcome := audit.Administrator, " accepted"
			if actor == "local-console" {
				who = audit.Console
			}
			if err != nil {
				// Only an answer from the other server is a refusal. With
				// no answer, or one that could not be checked, that server
				// may have taken the request: its own record says.
				outcome = " not confirmed: " + err.Error()
				if strings.HasPrefix(err.Error(), "peer refused") || errors.Is(err, errOlderPeer) {
					outcome = " refused: " + err.Error()
				}
			}
			s.audit(audit.CommandSent, who, q.Node, auditSafe(commandWords(q)+outcome))
		}
		return
	}
	switch q.Operation {
	case "status":
		on, err := s.maintenance()
		profiles, e := s.profiles()
		if err == nil {
			err = e
		}
		type row struct {
			ID          string   `json:"id"`
			Kind        string   `json:"kind"`
			Name        string   `json:"name"`
			Owner       bool     `json:"owner"`
			Phase       string   `json:"phase"`
			Destination string   `json:"destination,omitempty"`
			Peers       []string `json:"peers"`
			ArchiveMiB  uint64   `json:"archive_mib"`
			ExpandedMiB uint64   `json:"expanded_mib"`
			MemoryMiB   uint64   `json:"memory_mib"` // the saved memory figure (D-084)
			Transaction string   `json:"transaction,omitempty"`
			KeptStopped bool     `json:"kept_stopped,omitempty"`
			// Why the last start on this server failed: a fixed word, and
			// where LXC's own log is (OL-064). Never the log's text.
			StartFailure string `json:"start_failure,omitempty"`
			StartLog     string `json:"start_log,omitempty"`
		}
		rows := []row{}
		for _, p := range profiles {
			phase, grant, e := s.ledger().Observation(p.ID)
			if e != nil {
				err = e
				break
			}
			dest := ""
			if grant.Source == s.NodeID() {
				dest = grant.Destination
			}
			class, log := s.startFailure(p)
			rows = append(rows, row{p.ID, p.Kind, p.Name, s.ledger().MayStart(p.ID), phase, dest, p.Peers, ceilingMiB(p.Guest.Archive), ceilingMiB(p.Guest.Expanded), ceilingMiB(p.Guest.Memory), grant.Transaction, grant.KeepStopped, class, log})
		}
		access, _ := r.Context().Value(callerAccessKey{}).(federation.LinkAccess)
		canOperate := local || access.Allow.Workloads
		write(w, map[string]any{"maintenance": on, "unlocked": s.Write.Available() && canOperate, "workload_access": canOperate, "controls_wanted": s.ControlsWanted(), "session": s.Federation.Inventory.Available(), "profiles": rows, "stopped_lxc": true}, err)
		return
	case "cancel":
		if !id(q.Name) {
			write(w, nil, errors.New("invalid task ID"))
			return
		}
		t, e := s.Jobs.CancelQueued(q.Name, actor)
		write(w, t, e)
		return
	case "history", "detail":
		path := "/tasks"
		if q.Operation == "detail" {
			if !id(q.Name) {
				write(w, nil, errors.New("invalid task ID"))
				return
			}
			path += "/" + q.Name
		}
		mux := http.NewServeMux()
		s.Jobs.Register(mux)
		ctx := r.Context()
		if local || s.checkAccess(ctx, actor, "workload") == nil {
			ctx = tasks.WithTransfer(ctx, s.copies.snapshot)
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", path, nil)
		mux.ServeHTTP(w, req)
		return
	case "start", "stop", "restart":
		if !inventory.ValidAction(q.Kind, q.Name, q.Operation) {
			write(w, nil, errors.New("invalid workload"))
			return
		}
	case "maintenance-on", "maintenance-off":
	case "remove-retained":
		if !local || !id(q.Workload) || !id(q.Transaction) {
			write(w, nil, errors.New("retained data removal requires the source administrator and an exact move"))
			return
		}
	case "increase-storage":
		if !local {
			write(w, nil, errors.New("open the workload owner or destination MOS page to change that node's approved storage limits and saved memory figure"))
			return
		}
		if !validStorageIncrease(q) {
			write(w, nil, errors.New("select an existing workload and positive storage limits in MiB (and, if you raise it, a memory figure in MiB)"))
			return
		}
	case "prepare-compose", "prepare-lxc":
		if !inventory.ValidAction("lxc", q.Name, "start") || !id(q.Destination) || q.Destination == q.Node {
			write(w, nil, errors.New("invalid LXC placement"))
			return
		}
	case "plan", "auto-move":
		if q.Operation == "auto-move" && !id(q.ReviewID) {
			write(w, nil, errPlanRequired)
			return
		}
		if !validPlan(q) {
			write(w, nil, errors.New("select a container or Compose project and a linked destination; an automatic move also needs positive memory and storage sizes in MiB"))
			return
		}
	case "resume-move":
		if !id(q.Transaction) || !id(q.Workload) || !id(q.Destination) || q.Node == q.Destination {
			write(w, nil, errResumeChanged)
			return
		}
	case "move", "preview", "evacuate", "preview-evacuation":
		if !id(q.Destination) || q.Destination == q.Node || q.Operation != "evacuate" && q.Operation != "preview-evacuation" && !id(q.Workload) {
			write(w, nil, errors.New("invalid migration destination or workload"))
			return
		}
	default:
		write(w, nil, errors.New("invalid operation"))
		return
	}
	if !id(q.Key) {
		write(w, nil, errors.New("request UUID required"))
		return
	}
	payload, _ := json.Marshal(queuedCommand{q, accessReview})
	t, e := s.Jobs.Enqueue(actor, q.Key, q.Operation, string(payload))
	write(w, t, e)
	if e == nil && !local && t.Fresh {
		// (A request sent again after a lost answer gets the same task and
		// is not recorded a second time.)
		// A linked server asked: name it. The task's own entries say only
		// "a linked server" (OL-084).
		s.audit(audit.CommandReceived, audit.Peer, actor, auditSafe(commandWords(q)+" task recorded"))
	}
}

// commandWords names a command for the activity record: the operation and,
// when it has one, the workload as "kind/name".
func commandWords(q Command) string {
	if (q.Kind == "lxc" || q.Kind == "compose" || q.Kind == "docker") && inventory.ValidAction(q.Kind, q.Name, "start") {
		return q.Operation + " " + q.Kind + "/" + q.Name
	}
	return q.Operation
}

// notOwnedHere is the refusal for a start of a workload that this server's
// record does not allow to start here, in words that say where to look.
func notOwnedHere(kind, name string) error {
	return migration.Refused(fmt.Sprintf("start refused: by MOS NodeControl's record %s/%s may not start on this server: it was moved to another server, a move of it is not finished, or its record cannot be read. Starting it here could run it twice. See Manage → Moves", kind, name))
}

func (s *Service) ledger() migration.Ledger {
	return migration.Ledger{Dir: filepath.Join(s.Config.StateDir, "authority"), Node: s.NodeID()}
}

// ensureLedgerDir creates the authority ledger's folder, unless the plugin's
// folder on the state pool has gone missing: then it refuses instead of
// making fresh, empty state in its place (OL-062).
func (s *Service) ensureLedgerDir() error {
	if err := mos.CheckPrivateFolder(s.Config.StatePoolRoot()); err != nil {
		return err
	}
	return os.MkdirAll(s.ledger().Dir, 0700)
}

// The initiating peer can be different from either side of a move. Carry its
// authenticated identity across the worker's local phases and lock waits.
type initiatingPeerKey struct{}

type writeRevisionKey struct{}

// A running command or transfer belongs to one interval of unlocked
// controls. Never let an intervening lock be hidden by reconnecting.
// A new recovery command starts with a fresh context and checks the
// durable transaction again.
func (s *Service) pinWrite(ctx context.Context) context.Context {
	if ctx.Value(writeRevisionKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, writeRevisionKey{}, s.Write.AccessRevision())
}

func (s *Service) currentWrite(ctx context.Context) bool {
	want, bound := ctx.Value(writeRevisionKey{}).(uint64)
	current := s.Write.AccessRevision()
	return current != 0 && (!bound || current == want)
}

func (s *Service) writeAuthority(ctx context.Context, participant string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.currentWrite(ctx) || !s.Write.Authorized(ctx) || !s.currentWrite(ctx) {
		return errors.New("write access locked")
	}
	requester, _ := ctx.Value(initiatingPeerKey{}).(string)
	if participant == "" && requester == "" {
		return nil
	}
	for _, node := range []string{requester, participant} {
		if node != "" {
			if err := s.checkAccess(ctx, node, "workload"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) Execute(ctx context.Context, t tasks.Task, payload string, progress func(int, string) error) error {
	if tasks.IsLiveVM(t.Operation) {
		return s.executeLiveVM(ctx, t, payload, progress)
	}
	if t.Operation == tasks.MoveStoppedVM {
		return s.executeStoppedVM(ctx, t, payload, progress)
	}
	var queued queuedCommand
	if err := decode(strings.NewReader(payload), &queued); err != nil {
		return err
	}
	q := queued.Command
	if err := s.ready(); err != nil {
		return err
	}
	ctx = s.pinWrite(ctx)
	if id(t.Actor) {
		ctx = context.WithValue(ctx, initiatingPeerKey{}, t.Actor)
		ctx = context.WithValue(ctx, callerAccessKey{}, federation.LinkAccess{NodeID: t.Actor, Review: queued.AccessReview})
	}
	if err := s.writeAuthority(ctx, ""); err != nil {
		return err
	}
	if id(t.Actor) && q.RequestedBy != "" {
		if err := progress(10, fmt.Sprintf("Requested by %s on enrolled node %s", q.RequestedBy, t.Actor)); err != nil {
			return err
		}
	}
	if t.Operation == q.Operation {
		ctx = context.WithValue(ctx, moveWorkerKey{}, t.ID)
	}
	switch q.Operation {
	case "remove-retained":
		if id(t.Actor) {
			return errors.New("retained data removal requires the source administrator")
		}
		return s.removeRetained(ctx, q)
	case "increase-storage":
		if id(t.Actor) {
			return errors.New("storage limits and the saved memory figure require a local administrator")
		}
		return s.increaseStorage(ctx, q)
	case "prepare-compose":
		return s.prepareCompose(ctx, q, progress)
	case "prepare-lxc":
		return s.prepareLXC(ctx, q, progress)
	case "preview":
		message, err := s.preview(ctx, q, t.ID, nil)
		if err != nil {
			return err
		}
		return progress(90, message)
	case "move":
		return s.move(ctx, q.Workload, q.Destination, t.ID, progress)
	case "resume-move":
		if !id(q.Transaction) || q.Node != s.NodeID() || !id(q.Workload) || !id(q.Destination) || q.Node == q.Destination {
			return errResumeChanged
		}
		return s.moveFor(ctx, q.Workload, q.Destination, t.ID, moveExpectation{resume: q.Transaction}, progress)
	case "plan":
		p, err := s.makePlan(ctx, q)
		if err != nil {
			return err
		}
		s.reviewSource(ctx, &p)
		s.reviews.issue(t.Actor, q, &p, time.Now())
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		return progress(95, PlanPrefix+string(b))
	case "auto-move":
		if err := s.verifyReview(ctx, t.Actor, &q); err != nil {
			return err
		}
		return s.autoMove(ctx, q, t.ID, progress)
	case "evacuate", "preview-evacuation":
		return s.evacuate(ctx, q, t.ID, progress)
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if q.Operation == "maintenance-on" || q.Operation == "maintenance-off" {
		if err := s.writeAuthority(ctx, ""); err != nil {
			return err
		}
		return s.setMaintenance(q.Operation == "maintenance-on")
	}
	if q.Operation != "stop" {
		on, err := s.maintenance()
		if err != nil {
			return errors.New("the maintenance state of this server could not be read; nothing was started")
		}
		if on {
			return errors.New("this server is in maintenance, so nothing is started on it; choose Leave maintenance first")
		}
		profiles, err := s.profiles()
		if err != nil {
			return err
		}
		for _, p := range profiles {
			if p.Kind == q.Kind && p.Name == q.Name && !s.ledger().MayStart(p.ID) {
				return notOwnedHere(q.Kind, q.Name)
			}
		}
		if q.Kind == "docker" {
			snapshot := s.Federation.Inventory.Read(ctx)
			if snapshot.Status != "ok" {
				return errors.New("this server could not read its full workload list from MOS (no MOS session is connected, or MOS did not answer for every workload type), so it cannot check that this Docker container is not part of a Compose project that was moved away. Nothing was started. Select Connect MOS session on this server's MOS NodeControl page, or wait a moment, then try again")
			}
			for _, w := range snapshot.Items {
				if w.Kind == "docker" && w.Name == q.Name && w.Compose != "" {
					for _, p := range profiles {
						// MOS names the Docker project compose_<name>; a container
						// without MOS's own labels carries only that name.
						if p.Kind == "compose" && (p.Name == w.Compose || "compose_"+p.Name == w.Compose) && !s.ledger().MayStart(p.ID) {
							return notOwnedHere("compose", p.Name)
						}
					}
				}
			}
		}
	}
	if err := progress(25, fmt.Sprintf("%s %s %s on node %s", q.Operation, q.Kind, q.Name, q.Node)); err != nil {
		return err
	}
	if err := s.writeAuthority(ctx, ""); err != nil {
		return err
	}
	if err := s.Write.Action(ctx, q.Kind, q.Name, q.Operation); err != nil {
		return err
	}
	return s.Federation.Inventory.Confirm(ctx, q.Kind, q.Name, q.Operation)
}

func (s *Service) audit(kind, actor, subject, detail string) {
	if s.Audit != nil {
		s.Audit(kind, actor, subject, detail)
	}
}
