package inventory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"time"
)

const stackRoute = "/docker/mos/compose/stacks"

func (a *Adapter) stackRequest(ctx context.Context, method, path string, body, out any) error {
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return errors.New("connect MOS on this server first")
	}
	var reader io.Reader
	if body != nil {
		data, e := json.Marshal(body)
		if e != nil {
			return e
		}
		reader = bytes.NewReader(data)
	}
	req, e := http.NewRequestWithContext(ctx, method, a.base+path, reader)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := *a.client
	c.Timeout = 2 * time.Minute
	res, e := c.Do(req)
	if e != nil {
		return errors.New("MOS stack request interrupted; retry the same preparation")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("MOS stack operation returned HTTP %d", res.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
	}
	return nil
}
func (a *Adapter) AppData(ctx context.Context) (string, error) {
	var settings struct{ AppData string }
	e := a.stackRequest(ctx, "GET", "/mos/settings/docker", nil, &settings)
	if e == nil && (!filepath.IsAbs(settings.AppData) || filepath.Clean(settings.AppData) != settings.AppData) {
		e = errors.New("MOS Docker AppData is not a canonical absolute directory")
	}
	return settings.AppData, e
}
func (a *Adapter) TemplateExists(ctx context.Context, name string) (bool, error) {
	var templates struct{ Installed, Removed []string }
	e := a.stackRequest(ctx, "GET", "/docker/mos/compose/templates", nil, &templates)
	if e != nil {
		return false, e
	}
	if templates.Installed == nil || templates.Removed == nil {
		return false, errors.New("MOS template inventory unavailable")
	}
	if slices.Contains(templates.Removed, name) {
		return false, errors.New("a removed MOS template has this name; choose another destination")
	}
	return slices.Contains(templates.Installed, name), nil
}
func (a *Adapter) StackDigest(ctx context.Context, name string) (string, bool, error) {
	if !workloadName.MatchString(name) {
		return "", false, errors.New("invalid stack name")
	}
	var stack struct {
		Name, Yaml, Env string
		Running         bool
	}
	e := a.stackRequest(ctx, "GET", stackRoute+"/"+name, nil, &stack)
	if e != nil {
		return "", false, e
	}
	if stack.Name != name || len(stack.Yaml) == 0 || len(stack.Yaml) > 65536 || stack.Env != "" {
		return "", false, errors.New("stack requires a self-contained MOS Compose definition")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(stack.Yaml))), stack.Running, nil
}
func (a *Adapter) SetStack(ctx context.Context, name, yaml string, create bool) error {
	if !workloadName.MatchString(name) {
		return errors.New("invalid stack name")
	}
	method, path := "PUT", stackRoute+"/"+name
	if create {
		method, path = "POST", stackRoute
	}
	// A destination is deliberately gated. MOS can report a deployment warning
	// after persisting its definition. The caller verifies the digest and state.
	return a.stackRequest(ctx, method, path, map[string]any{"name": name, "yaml": yaml, "no_autoupdate": true}, nil)
}
