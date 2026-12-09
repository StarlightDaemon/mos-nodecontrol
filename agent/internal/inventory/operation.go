package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// MOS marks an LXC container while it runs a backup, a restore, a snapshot
// or a clone of it, and refuses its own start and stop meanwhile (mos-api
// src/services/lxc.service.js: activeOperations L48, shown as
// active_operation in GET /lxc/containers L373 to L390, checked by
// startContainer and stopContainer L458 to L494). A move must not stop,
// rename or write a container while MOS works on it (platform review B3).

// operationName limits what is repeated from MOS's answer.
func operationName(op string) string {
	for _, r := range op {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') || len(op) > 32 {
			return "operation"
		}
	}
	return op
}

// LXCOperation returns MOS's operation in progress on the LXC container
// name, or "" when there is none. It needs the MOS session; without it, or
// when MOS's answer cannot be read, it returns an error, and callers refuse.
func (a *Adapter) LXCOperation(ctx context.Context, name string) (string, error) {
	if !workloadName.MatchString(name) {
		return "", errors.New("invalid container name")
	}
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return "", errors.New("workload controls are locked: connect the MOS session, so the plugin can check that MOS is not backing up, restoring or copying this container")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/lxc/containers", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", errors.New("MOS's container list cannot be read, so it is not known whether MOS is working on this container")
	}
	defer resp.Body.Close()
	type row struct {
		Name            string  `json:"name"`
		ActiveOperation *string `json:"active_operation"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var rows []row
	if err == nil && resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &rows) != nil {
		var envelope struct {
			Containers []row `json:"containers"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			rows = envelope.Containers
		}
	}
	if err != nil || resp.StatusCode != http.StatusOK || rows == nil {
		return "", errors.New("MOS's container list cannot be read, so it is not known whether MOS is working on this container")
	}
	for _, r := range rows {
		if r.Name == name && r.ActiveOperation != nil && *r.ActiveOperation != "" {
			return operationName(*r.ActiveOperation), nil
		}
	}
	return "", nil
}

// CLIOperation looks for MOS's own command-line tool working on the LXC
// container name. mos-api_cli runs the LXC service in its own process
// (mos-rootfs usr/local/bin/mos-api_cli: lxc:backup L184 to L203,
// lxc:snapshot L205 to L224), so its operations are not in the API's list
// above. procRoot is "/proc" on a server. It returns the command, or "".
func CLIOperation(procRoot, name string) string {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() || strings.TrimLeft(e.Name(), "0123456789") != "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "cmdline"))
		if err != nil || len(raw) > 64<<10 {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		for i, arg := range args {
			if filepath.Base(arg) != "mos-api_cli" {
				continue
			}
			if i+2 < len(args) && (args[i+1] == "lxc:backup" || args[i+1] == "lxc:snapshot") && args[i+2] == name {
				return args[i+1]
			}
			break
		}
	}
	return ""
}
