package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/google/uuid"
)

// Deploying one Compose project to several servers (F-12, D-073). Each copy
// is its own workload with its own owner: MOS NodeControl does not keep the
// copies in step and never moves one onto another.

const (
	DeployFile     = "deploy-allowed.json"
	deployRequests = "deploy-requests.json"
	// maxYAML is what fits the page's sealed request (32 KiB, D-073).
	maxYAML      = 16 << 10
	keptRequests = 256
)

var requestPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// deployName is the project-name rule for deploys. MOS runs Compose in
// <appdata>/compose_<stack> without -p, so Compose names the project after
// that folder in lower case (D-080): only a lower-case name gives a project
// no other stack can reach. MOS itself takes 2 to 64 letters, digits, _ and -
// (mos-api src/services/dockercompose.service.js L263 to L275); the move
// path takes up to 63 (runtime/compose_plan.py project_name). This is both.
var deployName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,62}$`)

// topLevelName finds a top-level name: key in a Compose file, quoted or not:
// Compose would use it as the project name instead of the folder's
// (runtime/compose_plan.py no_project_name holds the same pattern).
var topLevelName = regexp.MustCompile(`(?m)^(?:\x{FEFF})?["']?name["']?[ \t]*:`)

// topLevelKey is the one form a top-level line may take: a plain key at
// the start of the line, then a colon and a space or the line end.
var topLevelKey = regexp.MustCompile(`^([a-z][a-z0-9_-]*|x-[A-Za-z0-9_.-]+):(?:[ \t]|$)`)

const topLevelShape = "the Compose definition's top level must be plain keys at the start of a line, with LF or CRLF line ends (no {…} or JSON form, indented top level, ?, tags, anchors, merge keys or quoted keys there): another form could carry a top-level name:, which Compose would use as the project name"

// composeTopLevel says why the top level of a Compose file is not accepted,
// "" when it is. YAML has many ways to write a key, and a text search cannot
// know them all, so only one shape is accepted: every line at the start of
// a line is a plain key other than name (runtime/compose_plan.py
// no_project_name and page/src/deploy.js apply the same rule).
func composeTopLevel(y string) string {
	if topLevelName.MatchString(y) {
		return "a top-level name: in the Compose definition is not accepted: Compose would use it as the project name, which could be another project's"
	}
	y = strings.TrimPrefix(y, "\ufeff")
	if strings.ContainsAny(y, "\u0085\u2028\u2029\ufeff") {
		return topLevelShape
	}
	keys := 0
	for _, line := range strings.Split(y, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.Contains(line, "\r") {
			return topLevelShape
		}
		rest := strings.TrimLeft(line, " \t")
		if rest == "" || strings.HasPrefix(rest, "#") {
			continue
		}
		if line[0] == ' ' {
			if keys == 0 {
				return topLevelShape
			}
			continue
		}
		if keys == 0 && strings.TrimRight(line, " ") == "---" {
			continue
		}
		m := topLevelKey.FindStringSubmatch(line)
		if m == nil {
			return topLevelShape
		}
		if m[1] == "name" {
			return "a top-level name: in the Compose definition is not accepted: Compose would use it as the project name, which could be another project's"
		}
		keys++
	}
	return ""
}

// deployProblem says why a project name and definition cannot be deployed,
// or "".
func deployProblem(name, yaml string) string {
	if !deployName.MatchString(name) {
		return "the project name must be 2 to 63 lower-case letters, digits, _ or -, starting with a letter or digit: MOS's Compose names the project in lower case, so another name could reach another project"
	}
	if !validYAML(yaml) {
		return "the Compose definition must be 1 byte to 16 KiB of text"
	}
	return composeTopLevel(yaml)
}

type deployFile struct {
	Version int  `json:"version"`
	Allowed bool `json:"allowed"`
}

// DeployRequest is what a linked server sends. There is no .env: no secret
// travels.
type DeployRequest struct {
	RequestID string `json:"request_id"`
	Name      string `json:"name"`
	YAML      string `json:"yaml"`
	Start     bool   `json:"start"`
}

// DeployAnswer is the receiver's answer.
type DeployAnswer struct {
	Created bool   `json:"created"`
	Started bool   `json:"started"`
	Message string `json:"message"`
}

// DeployResult is one server's outcome, for the page.
type DeployResult struct {
	Node string `json:"node"`
	DeployAnswer
}

type requestsFile struct {
	Version int                     `json:"version"`
	Done    map[string]DeployAnswer `json:"done"`
	Order   []string                `json:"order"`
}

var deployMu sync.Mutex

// deployState is the one send running or last finished, in memory.
type deployState struct {
	mu      sync.Mutex
	Running bool           `json:"running"`
	Name    string         `json:"name,omitempty"`
	Waiting []string       `json:"waiting"`
	Results []DeployResult `json:"results"`
}

// DeployView answers GET /deploy.
type DeployView struct {
	Allowed bool           `json:"allowed"`
	Running bool           `json:"running"`
	Name    string         `json:"name,omitempty"`
	Waiting []string       `json:"waiting"`
	Results []DeployResult `json:"results"`
}

func (s *Service) deployView() DeployView {
	d := &s.deploys
	d.mu.Lock()
	defer d.mu.Unlock()
	v := DeployView{Allowed: s.deployAllowed(), Running: d.Running, Name: d.Name, Waiting: append([]string{}, d.Waiting...), Results: append([]DeployResult{}, d.Results...)}
	return v
}

func (s *Service) deployAllowed() bool {
	var f deployFile
	return readJSON(filepath.Join(s.Config.StateDir, DeployFile), 1<<10, &f) == nil && f.Allowed
}

func (s *Service) saveDeployAllowed(on bool) error {
	tagsMu.Lock()
	defer tagsMu.Unlock()
	return writeJSON(s.Config.StateDir, DeployFile, deployFile{Version: 1, Allowed: on})
}

// ServeDeploy answers GET /deploy on the local socket.
func (s *Service) ServeDeploy(w http.ResponseWriter, _ *http.Request) {
	write(w, s.deployView(), nil)
}

func validYAML(y string) bool {
	return len(y) > 0 && len(y) <= maxYAML && utf8.ValidString(y) && !strings.ContainsRune(y, 0)
}

// receiveDeploy creates a Compose project through MOS's own Compose API,
// once per request ID.
func (s *Service) receiveDeploy(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var q DeployRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxYAML+4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || !requestPattern.MatchString(q.RequestID) || !inventory.ValidAction("compose", q.Name, "start") || !validYAML(q.YAML) {
		http.Error(w, "invalid deploy request", http.StatusBadRequest)
		return
	}
	// Refusals that need nothing from MOS come first, before anything is
	// recorded, and are recorded at most once an hour per sender and reason:
	// a linked server cannot fill the activity record with refused deploys.
	if why := s.deployFirstCheck(r.Context(), q); why != "" {
		s.deployRefused(actor, q.Name, why)
		write(w, DeployAnswer{Message: why}, nil)
		return
	}
	deployMu.Lock()
	defer deployMu.Unlock()
	path := filepath.Join(s.Config.StateDir, deployRequests)
	var done requestsFile
	if readJSON(path, 256<<10, &done) != nil || done.Done == nil {
		done = requestsFile{Version: 1, Done: map[string]DeployAnswer{}}
	}
	if prior, ok := done.Done[q.RequestID]; ok {
		prior.Message = "already handled: " + prior.Message
		write(w, prior, nil)
		return
	}
	a := s.deployHere(r.Context(), actor, q)
	done.Done[q.RequestID] = a
	done.Order = append(done.Order, q.RequestID)
	for len(done.Order) > keptRequests {
		delete(done.Done, done.Order[0])
		done.Order = done.Order[1:]
	}
	_ = writeJSON(s.Config.StateDir, deployRequests, done)
	if !a.Created {
		s.deployRefused(actor, q.Name, a.Message)
		write(w, a, nil)
		return
	}
	detail := q.Name + " created, stopped"
	if a.Started {
		detail = q.Name + " created, started"
	}
	s.audit(audit.DeployReceived, audit.Peer, actor, auditSafe(detail))
	write(w, a, nil)
}

// deployFirstCheck is what a deploy needs before anything is recorded.
func (s *Service) deployFirstCheck(ctx context.Context, q DeployRequest) string {
	if !s.deployAllowed() {
		return "deploying Compose projects from linked servers is off on this server; an administrator turns it on under Manage → This server"
	}
	if why := deployProblem(q.Name, q.YAML); why != "" {
		return why
	}
	if s.Write == nil || !s.Write.Authorized(ctx) {
		return "workload controls are off on this server"
	}
	return ""
}

// deployRefused records a refused deploy at most once an hour per sender and
// reason. The project name is in the entry but not in the key, so new names
// do not make new entries.
func (s *Service) deployRefused(node, name, why string) {
	if s.recentlyNoted("deploy|"+node+"|"+why, time.Hour) {
		return
	}
	s.audit(audit.DeployReceived, audit.Peer, node, auditSafe(name+" refused: "+why))
}

func (s *Service) deployHere(ctx context.Context, actor string, q DeployRequest) DeployAnswer {
	refuse := func(why string) DeployAnswer { return DeployAnswer{Message: why} }
	if why := s.deployFirstCheck(ctx, q); why != "" {
		return refuse(why)
	}
	if s.Federation == nil || s.Federation.Inventory == nil {
		return refuse("the workload list could not be read")
	}
	snap := s.Federation.Inventory.Read(ctx)
	if snap.Status != "ok" {
		return refuse("the workload list could not be read")
	}
	// Compose folds a stack name to lower case, and MOS labels a stack's
	// containers with compose_<stack> as their project: any of these, in
	// any case, is the same project.
	for _, w := range snap.Items {
		if (w.Kind == "compose" && strings.EqualFold(w.Name, q.Name)) || strings.EqualFold(w.Compose, q.Name) || strings.EqualFold(w.Compose, "compose_"+q.Name) {
			return refuse("a Compose project named " + q.Name + " exists here")
		}
	}
	// A move profile of that name means MOS NodeControl keeps ownership of
	// a project with this name here (perhaps a fenced or retained copy).
	profiles, err := s.profiles()
	if err != nil {
		return refuse("the move records could not be read")
	}
	for _, p := range profiles {
		if p.Kind == "compose" && strings.EqualFold(p.Name, q.Name) {
			return refuse("MOS NodeControl has a move record for a project named " + q.Name + " here")
		}
	}
	if exists, err := s.Write.TemplateExists(ctx, q.Name); err != nil {
		return refuse(err.Error())
	} else if exists {
		return refuse("a MOS template named " + q.Name + " exists here")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// MOS's create pulls the images and starts the project
	// (mos-api src/services/dockercompose.service.js L833, L942-L949).
	if err := s.checkAccess(ctx, actor, "deploy"); err != nil {
		return refuse(err.Error())
	}
	if why := s.deployFirstCheck(ctx, q); why != "" {
		return refuse(why)
	}
	if err := s.Write.SetStack(ctx, q.Name, q.YAML, true); err != nil {
		return refuse("MOS did not confirm the project (it may still be pulling images; look in MOS on this server before sending again): " + err.Error())
	}
	if q.Start {
		return DeployAnswer{Created: true, Started: true, Message: "created and started"}
	}
	if err := s.Write.Action(ctx, "compose", q.Name, "stop"); err != nil {
		return DeployAnswer{Created: true, Started: true, Message: "created; MOS started it and it could not be stopped (" + err.Error() + ")"}
	}
	return DeployAnswer{Created: true, Message: "created and stopped (MOS starts a new project; it was stopped as asked)"}
}

// sendDeploy is the sealed administrator action. It checks the request,
// then sends one signed request per server, one server after another, each
// with its own request ID, in the background: MOS pulls images before it
// answers, and the page's call through MOS ends after 10 seconds.
func (s *Service) sendDeploy(nodes []string, name, yaml string, start bool) error {
	if why := deployProblem(name, yaml); why != "" {
		return errors.New(why)
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return err
	}
	linked := map[string]bool{}
	for _, p := range peers {
		linked[p.NodeID] = true
	}
	list := []string{}
	seen := map[string]bool{}
	for _, node := range nodes {
		if !linked[node] {
			return errors.New("choose linked servers only")
		}
		if !seen[node] {
			seen[node] = true
			list = append(list, node)
		}
	}
	if len(list) == 0 || len(list) > 32 {
		return errors.New("choose one to 32 linked servers")
	}
	d := &s.deploys
	d.mu.Lock()
	if d.Running {
		d.mu.Unlock()
		return errors.New("a deploy is still being sent; wait for it to finish")
	}
	d.Running, d.Name, d.Waiting, d.Results = true, name, append([]string{}, list...), []DeployResult{}
	d.mu.Unlock()
	go func() {
		for _, node := range list {
			q := DeployRequest{RequestID: uuid.NewString(), Name: name, YAML: yaml, Start: start}
			var a DeployAnswer
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
			err := s.rpc(ctx, node, "deploy", q, &a)
			cancel()
			switch {
			case errors.Is(err, errOlderPeer):
				a = DeployAnswer{Message: err.Error()}
			case err != nil:
				a = DeployAnswer{Message: "no answer: " + strings.TrimSuffix(err.Error(), "; check task history") + " (it may still have been created; look on that server before sending again)"}
			}
			detail := name + " refused: " + a.Message
			if a.Created {
				detail = name + " created"
			}
			s.audit(audit.DeploySent, audit.Administrator, node, auditSafe(detail))
			d.mu.Lock()
			d.Waiting = d.Waiting[1:]
			d.Results = append(d.Results, DeployResult{Node: node, DeployAnswer: a})
			d.mu.Unlock()
		}
		d.mu.Lock()
		d.Running = false
		d.mu.Unlock()
	}()
	return nil
}
