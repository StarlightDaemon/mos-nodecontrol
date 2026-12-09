package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Remote maintenance (OL-057, D-069) uses MOS's own update and power
// routes with the administrator session workload controls hold, exactly as
// MOS's own buttons do: mos-api src/routes/plugins.routes.js L467 and L523
// (updatecheck, update), src/routes/system.routes.js L1050 (power/reboot)
// and L1106 (power/shutdown).

// PluginVersion is one entry of MOS's plugin update check.
type PluginVersion struct {
	Plugin    string  `json:"plugin"`
	Installed string  `json:"installed"`
	Available *string `json:"available"`
}

func (a *Adapter) adminPost(ctx context.Context, path string, body, out any) error {
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return errors.New("workload controls are off on this server")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	c := *a.client
	c.Timeout = 2 * time.Minute
	res, err := c.Do(req)
	if err != nil {
		return errors.New("MOS did not answer")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("MOS answered HTTP %d", res.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
	}
	return nil
}

// PluginUpdateCheck runs MOS's plugin update check.
func (a *Adapter) PluginUpdateCheck(ctx context.Context) ([]PluginVersion, error) {
	var out []PluginVersion
	if err := a.adminPost(ctx, "/mos/plugins/updatecheck", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PluginUpdate asks MOS to update one plugin; MOS downloads and installs
// the release its update check found, in the background.
func (a *Adapter) PluginUpdate(ctx context.Context, plugin string) error {
	return a.adminPost(ctx, "/mos/plugins/update", map[string]string{"plugin": plugin}, nil)
}

// Power asks MOS to restart ("reboot") or shut down ("shutdown") the
// server, in MOS's own order.
func (a *Adapter) Power(ctx context.Context, action string) error {
	if action != "reboot" && action != "shutdown" {
		return errors.New("unknown power action")
	}
	return a.adminPost(ctx, "/system/power/"+action, map[string]any{}, nil)
}
