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
	a := s.deployHere(r.Context(), q)
	done.Done[q.RequestID] = a
	done.Order = append(done.Order, q.RequestID)
	for len(done.Order) > keptRequests {
		delete(done.Done, done.Order[0])
		done.Order = done.Order[1:]
	}
	_ = writeJSON(s.Config.StateDir, deployRequests, done)
	detail := q.Name + " refused: " + a.Message
	if a.Created {
		detail = q.Name + " created, stopped"
		if a.Started {
			detail = q.Name + " created, started"
		}
	}
	s.audit(audit.DeployReceived, audit.Peer, actor, auditSafe(detail))
	write(w, a, nil)
}

func (s *Service) deployHere(ctx context.Context, q DeployRequest) DeployAnswer {
	refuse := func(why string) DeployAnswer { return DeployAnswer{Message: why} }
	if !s.deployAllowed() {
		return refuse("deploying Compose projects from linked servers is off on this server; an administrator turns it on under Manage → This server")
	}
	if s.Write == nil || !s.Write.Authorized(ctx) {
		return refuse("workload controls are off on this server")
	}
	if s.Federation == nil || s.Federation.Inventory == nil {
		return refuse("the workload list could not be read")
	}
	snap := s.Federation.Inventory.Read(ctx)
	if snap.Status != "ok" {
		return refuse("the workload list could not be read")
	}
	for _, w := range snap.Items {
		if (w.Kind == "compose" && w.Name == q.Name) || w.Compose == q.Name {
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
		if p.Kind == "compose" && p.Name == q.Name {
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
	if !inventory.ValidAction("compose", name, "start") {
		return errors.New("choose a project name: letters, digits, . _ and -")
	}
	if !validYAML(yaml) {
		return errors.New("the Compose definition must be 1 byte to 16 KiB of text")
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
			if err != nil {
				a = DeployAnswer{Message: "no answer: " + err.Error() + " (it may still have been created; look on that server before sending again)"}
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
