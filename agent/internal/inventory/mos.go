// Package inventory projects read-only MOS responses into the federation schema.
package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Workload struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Compose string `json:"compose,omitempty"`
}
type Snapshot struct {
	Status      string     `json:"status"`
	Items       []Workload `json:"items"`
	Unavailable []string   `json:"unavailable,omitempty"`
}
type Adapter struct {
	mu       sync.RWMutex
	revision uint64
	base     string
	token    string
	session  bool
	expires  time.Time
	client   *http.Client
}

func New(base string) *Adapter { return WithTransport(base, &http.Transport{DisableKeepAlives: true}) }

// WithTransport allows the node-local MOS client to use a private Unix socket
// transport in integration tests. Credential validation still checks the base.
func WithTransport(base string, transport http.RoundTripper) *Adapter {
	return &Adapter{base: base, client: &http.Client{
		Transport:     transport,
		Timeout:       1500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}
func (a *Adapter) validateCredential(token string) error {
	u, err := url.Parse(a.base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != "/api/v1" {
		return errors.New("configure mosAPIBase with a node-local /api/v1 endpoint")
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || !addr.IsLoopback() {
		return errors.New("MOS API must use a literal loopback address")
	}
	if len(token) == 0 || len(token) > 4096 || strings.ContainsAny(token, " \r\n\t") {
		return errors.New("invalid credential")
	}
	return nil
}
func (a *Adapter) Unlock(token string) error {
	if err := a.validateCredential(token); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session || a.token != token {
		a.revision++
	}
	a.session = false
	a.expires = time.Time{}
	a.token = token
	return nil
}

// UseSession keeps an already verified interactive login in memory until expiry.
func (a *Adapter) UseSession(token string) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("interactive MOS login required")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct{ Exp int64 }
	if err != nil || json.Unmarshal(b, &c) != nil || c.Exp <= time.Now().Unix() {
		return errors.New("MOS session expired")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.session || a.token != token {
		a.revision++
	}
	a.token = token
	a.session = true
	a.expires = time.Unix(c.Exp, 0)
	return nil
}
func (a *Adapter) Authorized(ctx context.Context) bool {
	a.mu.RLock()
	token, interactive, revision := a.token, a.session, a.revision
	a.mu.RUnlock()
	if !interactive {
		return token != ""
	}
	if _, err := a.VerifyAdministrator(ctx, token); err != nil {
		return false
	}
	// Locking or replacing the delegated session during MOS verification
	// takes effect before this operation is authorized.
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.session && revision == a.revision && a.token == token && time.Now().Before(a.expires)
}

// AdministratorProof validates the current interactive MOS administrator
// and returns an opaque account binding for a single request. It survives
// a new session by the same administrator. A static credential, a changed
// account or a locked session cannot authorize a saved VM move.
func (a *Adapter) AdministratorProof(ctx context.Context, request string) (string, error) {
	denied := errors.New("a current MOS administrator session is required for this request")
	a.mu.RLock()
	token, interactive, revision := a.token, a.session, a.revision
	a.mu.RUnlock()
	if !interactive || request == "" || ctx.Err() != nil {
		return "", denied
	}
	name, err := a.VerifyAdministrator(ctx, token)
	if err != nil {
		return "", denied
	}
	// VerifyAdministrator validated this exact session. Include the
	// account ID as well as the name in case a username is reused.
	body, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	var claims struct{ ID json.RawMessage }
	if err != nil || json.Unmarshal(body, &claims) != nil || len(claims.ID) == 0 {
		return "", denied
	}
	raw, err := json.Marshal(struct {
		Protocol, Request, Actor string
		ID                       json.RawMessage
	}{"nodecontrol/vm-account/1", request, name, claims.ID})
	if err != nil {
		return "", denied
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.session || revision != a.revision || token != a.token || !time.Now().Before(a.expires) || ctx.Err() != nil {
		return "", denied
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func (a *Adapter) Forget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revision++
	a.token = ""
}
func (a *Adapter) Read(ctx context.Context) Snapshot {
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	s := Snapshot{Status: "locked", Items: []Workload{}}
	if token == "" {
		return s
	}
	type result struct {
		kind  string
		items []Workload
		err   error
	}
	results := make(chan result, 3)
	for _, kind := range []string{"lxc", "docker", "compose"} {
		go func() { items, err := a.fetch(ctx, token, kind); results <- result{kind, items, err} }()
	}
	s.Status = "ok"
	for range 3 {
		r := <-results
		if r.err != nil {
			s.Unavailable = append(s.Unavailable, r.kind)
			s.Status = "partial"
		} else {
			s.Items = append(s.Items, r.items...)
		}
	}
	sort.Strings(s.Unavailable)
	sort.Slice(s.Items, func(i, j int) bool {
		if s.Items[i].Kind != s.Items[j].Kind {
			return s.Items[i].Kind < s.Items[j].Kind
		}
		return s.Items[i].Name < s.Items[j].Name
	})
	return s
}
func (a *Adapter) fetch(ctx context.Context, token, kind string) ([]Workload, error) {
	path := "/lxc/containers"
	if kind == "docker" {
		path = "/docker/containers/json?all=1"
	}
	if kind == "compose" {
		path = "/docker/mos/compose/stacks"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("inventory read failed")
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("response exceeds inventory limit")
	}
	return project(kind, data)
}

// Support a list or a containers envelope. Unknown layouts remain unavailable
// so a schema change cannot make populated nodes look empty.
func project(kind string, data []byte) ([]Workload, error) {
	type entry struct {
		Name    string            `json:"name"`
		Running *bool             `json:"running"`
		Names   []string          `json:"Names"`
		State   string            `json:"state"`
		Labels  map[string]string `json:"labels"`
	}
	var rows []entry
	if err := json.Unmarshal(data, &rows); err != nil {
		var envelope struct {
			Containers []entry `json:"containers"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			return nil, err
		}
		rows = envelope.Containers
	}
	if rows == nil || len(rows) > 2048 {
		return nil, errors.New("unknown or oversized inventory")
	}
	out := make([]Workload, 0, len(rows))
	seen := map[string]bool{}
	for _, r := range rows {
		name := r.Name
		if kind == "compose" && r.Running != nil {
			r.State = "stopped"
			if *r.Running {
				r.State = "running"
			}
		}
		if kind == "docker" && name == "" && len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		if name == "" || len(name) > 255 || r.State == "" || len(r.State) > 128 || seen[name] {
			return nil, errors.New("invalid workload identity or state")
		}
		seen[name] = true
		w := Workload{Kind: kind, Name: name, State: r.State}
		if kind == "docker" {
			w.Compose = r.Labels["mos.stack.name"]
			if w.Compose == "" {
				w.Compose = r.Labels["com.docker.compose.project"]
			}
			if len(w.Compose) > 255 {
				return nil, errors.New("invalid project name")
			}
		}
		out = append(out, w)
	}
	return out, nil
}

var workloadName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$")

func ValidAction(kind, name, verb string) bool {
	return workloadName.MatchString(name) && (kind == "compose" || kind == "lxc" || kind == "docker") && (verb == "start" || verb == "stop" || verb == "restart")
}
func (a *Adapter) Available() bool {
	return a.AccessRevision() != 0
}

// AccessRevision detects a lock or replacement during an operation, even
// when the original credential has since been restored. Local to this
// adapter only. Never use it in place of MOS administrator verification.
func (a *Adapter) AccessRevision() uint64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.token == "" || (a.session && !time.Now().Before(a.expires)) {
		return 0
	}
	return a.revision
}
func (a *Adapter) Action(ctx context.Context, kind, name, verb string) error {
	if !ValidAction(kind, name, verb) {
		return errors.New("invalid workload action")
	}
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return errors.New("local MOS write access is locked")
	}
	path := map[string]string{"compose": "/docker/mos/compose/stacks/", "lxc": "/lxc/containers/", "docker": "/docker/containers/"}[kind]
	req, err := http.NewRequestWithContext(ctx, "POST", a.base+path+name+"/"+verb, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := *a.client
	client.Timeout = 2 * time.Minute
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("MOS action transport failed; inspect workload before retry")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 || kind == "docker" && verb != "restart" && resp.StatusCode == 304 {
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && resp.StatusCode != 204 {
			var result struct {
				Success *bool
				Error   string
			}
			err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
			if err != nil && err != io.EOF || result.Success != nil && !*result.Success || result.Error != "" {
				return errors.New("MOS reported an unsuccessful action; inspect the native workload")
			}
		}
		return nil
	}
	return fmt.Errorf("MOS refused %s %s %s (HTTP %d)", kind, name, verb, resp.StatusCode)
}

// CheckStack confirms MOS's persistent stack definition matches the locally
// approved document. The response can contain environment data, so never log it.
func (a *Adapter) CheckStack(ctx context.Context, name string, digest [32]byte) error {
	if !workloadName.MatchString(name) {
		return errors.New("invalid stack")
	}
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return errors.New("stack discovery locked")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", a.base+"/docker/mos/compose/stacks/"+name, nil)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, e := a.client.Do(req)
	if e != nil {
		return errors.New("stack lookup failed")
	}
	defer resp.Body.Close()
	var stack struct {
		Name string
		Yaml string
		Env  string
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&stack) != nil || stack.Name != name || stack.Env != "" || sha256.Sum256([]byte(stack.Yaml)) != digest {
		return errors.New("MOS stack must match the locally approved template and use self-contained settings")
	}
	return nil
}

// Confirm reads back the state independently after MOS accepts the action.
func (a *Adapter) Confirm(ctx context.Context, kind, name, verb string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		a.mu.RLock()
		token := a.token
		a.mu.RUnlock()
		if token == "" {
			return errors.New("action sent; discovery locked before state verification")
		}
		items, err := a.fetch(ctx, token, kind)
		if err == nil {
			for _, w := range items {
				if w.Name != name {
					continue
				}
				state := strings.ToLower(w.State)
				if verb != "stop" && state == "running" || verb == "stop" && (state == "stopped" || state == "exited" || state == "created") {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("action sent; requested workload state was not observed")
		case <-time.After(time.Second):
		}
	}
}

// VerifyAdministrator accepts an interactive MOS JWT. The authenticated MOS
// endpoint checks its signature, expiration, MFA and current account role.
// Reading claims alone cannot prove an administrator login.
func (a *Adapter) VerifyAdministrator(ctx context.Context, token string) (string, error) {
	denied := errors.New("sign in to this MOS node with an administrator account")
	if err := a.validateCredential(token); err != nil {
		return "", err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", denied
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Role     string
		Username string
		ID       json.RawMessage
		Purpose  string
		Exp      int64
	}
	if err != nil || json.Unmarshal(body, &claims) != nil || claims.Role != "admin" || claims.Purpose != "" || len(claims.ID) == 0 || string(claims.ID) == "null" || claims.Exp <= time.Now().Unix() {
		return "", denied
	}
	if _, err = a.fetch(ctx, token, "lxc"); err != nil {
		return "", denied
	}
	if workloadName.MatchString(claims.Username) {
		return "mos-admin/" + claims.Username, nil
	}
	digest := sha256.Sum256(claims.ID)
	return fmt.Sprintf("mos-admin-%x", digest[:8]), nil
}
