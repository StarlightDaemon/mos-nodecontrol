// Package inventory projects read-only MOS responses into the federation schema.
package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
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
	mu     sync.RWMutex
	base   string
	token  string
	client *http.Client
}

func New(base string) *Adapter {
	return &Adapter{base: base, client: &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       1500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}
func (a *Adapter) Unlock(token string) error {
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
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = token
	return nil
}
func (a *Adapter) Forget() { a.mu.Lock(); defer a.mu.Unlock(); a.token = "" }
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
	results := make(chan result, 2)
	for _, kind := range []string{"lxc", "docker"} {
		go func() { items, err := a.fetch(ctx, token, kind); results <- result{kind, items, err} }()
	}
	s.Status = "ok"
	for range 2 {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/"+kind+"/containers", nil)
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
		Name   string            `json:"name"`
		Names  []string          `json:"Names"`
		State  string            `json:"state"`
		Labels map[string]string `json:"labels"`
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
		if kind == "docker" && name == "" && len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		if name == "" || len(name) > 255 || r.State == "" || len(r.State) > 128 || seen[name] {
			return nil, errors.New("invalid workload identity or state")
		}
		seen[name] = true
		w := Workload{Kind: kind, Name: name, State: r.State}
		if kind == "docker" {
			w.Compose = r.Labels["com.docker.compose.project"]
			if len(w.Compose) > 255 {
				return nil, errors.New("invalid project name")
			}
		}
		out = append(out, w)
	}
	return out, nil
}
