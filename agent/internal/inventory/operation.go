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
	rows, err := a.lxcOperations(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.Name == name && r.ActiveOperation != nil && *r.ActiveOperation != "" {
			return operationName(*r.ActiveOperation), nil
		}
	}
	return "", nil
}

// AnyLXCOperation returns one container MOS is working on and the
// operation, or "", "" when there is none. Errors as LXCOperation.
func (a *Adapter) AnyLXCOperation(ctx context.Context) (string, string, error) {
	rows, err := a.lxcOperations(ctx)
	if err != nil {
		return "", "", err
	}
	for _, r := range rows {
		if r.ActiveOperation != nil && *r.ActiveOperation != "" {
			name := r.Name
			if !workloadName.MatchString(name) {
				name = "(a container)"
			}
			return name, operationName(*r.ActiveOperation), nil
		}
	}
	return "", "", nil
}

type operationRow struct {
	Name            string  `json:"name"`
	ActiveOperation *string `json:"active_operation"`
}

func (a *Adapter) lxcOperations(ctx context.Context) ([]operationRow, error) {
	a.mu.RLock()
	token := a.token
	a.mu.RUnlock()
	if token == "" {
		return nil, errors.New("workload controls are locked: connect the MOS session, so the plugin can check that MOS is not backing up, restoring or copying a container")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/lxc/containers", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, errors.New("MOS's container list cannot be read, so it is not known whether MOS is working on a container")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var rows []operationRow
	if err == nil && resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &rows) != nil {
		var envelope struct {
			Containers []operationRow `json:"containers"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			rows = envelope.Containers
		}
	}
	if err != nil || resp.StatusCode != http.StatusOK || rows == nil {
		return nil, errors.New("MOS's container list cannot be read, so it is not known whether MOS is working on a container")
	}
	return rows, nil
}

// CLIOperation looks for MOS's own command-line tool working on the LXC
// container name, or for lxc-snapshot or lxc-copy naming it: MOS's page
// takes a snapshot with lxc-snapshot without marking the container (its
// createSnapshot sets no active_operation; candidate review M-04), and a
// copy reads the container the same way. mos-api_cli runs the LXC service in its own process
// (mos-rootfs usr/local/bin/mos-api_cli: lxc:backup L184 to L203,
// lxc:snapshot L205 to L224), so its operations are not in the API's list
// above. procRoot is "/proc" on a server. It returns the command, or "".
func CLIOperation(procRoot, name string) string {
	_, op := cliOperation(procRoot, name)
	return op
}

// AnyCLIOperation is CLIOperation for any container: it returns the
// container's name and the command, or "", "".
func AnyCLIOperation(procRoot string) (string, string) { return cliOperation(procRoot, "") }

func cliOperation(procRoot, name string) (string, string) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return "", ""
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
		if target, tool := lxcTool(args, name); tool != "" {
			return target, tool
		}
		for i, arg := range args {
			if filepath.Base(arg) != "mos-api_cli" {
				continue
			}
			if i+2 < len(args) && (args[i+1] == "lxc:backup" || args[i+1] == "lxc:snapshot") && (name == "" || args[i+2] == name) {
				target := args[i+2]
				if !workloadName.MatchString(target) {
					target = "(a container)"
				}
				return target, args[i+1]
			}
			break
		}
	}
	return "", ""
}

// lxcTool returns the container an lxc-snapshot or lxc-copy command line
// names (with -n, --name, or for a copy also -N, --newname) and the tool,
// when it is name or name is "". The tool may be run through a shell or
// another program, so every argument is looked at.
func lxcTool(args []string, name string) (string, string) {
	for i, arg := range args {
		tool := filepath.Base(arg)
		if tool != "lxc-snapshot" && tool != "lxc-copy" {
			continue
		}
		flags := []string{"-n", "--name"}
		if tool == "lxc-copy" {
			flags = append(flags, "-N", "--newname")
		}
		for j := i + 1; j < len(args); j++ {
			for _, flag := range flags {
				value, ok := "", false
				switch {
				case args[j] == flag && j+1 < len(args):
					value, ok = args[j+1], true
				case strings.HasPrefix(args[j], flag+"=") && strings.HasPrefix(flag, "--"):
					value, ok = strings.TrimPrefix(args[j], flag+"="), true
				case len(flag) == 2 && strings.HasPrefix(args[j], flag) && len(args[j]) > 2:
					value, ok = args[j][2:], true
				}
				if !ok || (name != "" && value != name) {
					continue
				}
				if !workloadName.MatchString(value) {
					value = "(a container)"
				}
				return value, tool
			}
		}
	}
	return "", ""
}
