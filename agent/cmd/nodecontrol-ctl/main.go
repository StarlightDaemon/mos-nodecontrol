// Command nodecontrol-ctl is the small command the plugin page calls through
// MOS's plugin query API (it is installed into /usr/bin/plugins/).
//
//	nodecontrol-ctl status [--strict]   print the agent's health JSON
//	nodecontrol-ctl version             print the version
//	nodecontrol-ctl discovered          servers found on the LAN and pairing state (read-only)
//	nodecontrol-ctl discovered servers  server list without pairing requests or events
//	nodecontrol-ctl pairing             pairing requests in both directions (read-only)
//	nodecontrol-ctl metrics local       this server's system metrics and one hour of history (read-only)
//	nodecontrol-ctl metrics cluster [--since CURSOR] [--res fine|coarse] [--current]
//	nodecontrol-ctl metrics node ID [--since CURSOR] [--res fine|coarse]
//	nodecontrol-ctl activity [local|cluster] [--since CURSOR]   the activity record (read-only)
//
// The query API discards stdout when a command exits non-zero, so "status"
// exits 0 even when the agent is not running and prints a JSON document with
// "status": "stopped" instead. Scripts that want a failing exit code use
// --strict.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "challenge":
		if len(args) != 1 {
			return usage()
		}
		return query("/desktop/challenge", true)
	case "control", "signed", "desktop":
		var payload any
		path := "/control"
		if args[0] == "desktop" {
			if len(args) != 5 {
				return usage()
			}
			path = "/desktop"
			payload = map[string]string{"server": args[1], "client": args[2], "iv": args[3], "data": args[4]}
		} else if args[0] == "signed" {
			if len(args) != 3 {
				return usage()
			}
			path = "/browser"
			payload = map[string]string{"message": args[1], "signature": args[2]}
		} else {
			q, err := control.Parse(args)
			if err != nil || (q.Operation != "status" && q.Operation != "history" && q.Operation != "detail") {
				return usage()
			}
			payload = q
		}
		cfg, err := config.Load(os.Getenv)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// Below MOS's 10 seconds for the page's query, above the agent's 7
		// for pairing, so the agent's answer arrives (platform review F5).
		ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
		defer cancel()
		b, _ := json.Marshal(payload)
		out, err := health.RequestBody(ctx, cfg.SocketPath(), "POST", path, "", bytes.NewReader(b))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Print(string(out))
		return 0
	case "version":
		fmt.Println(version.String())
		return 0
	case "workloads":
		return query("/workloads", true)
	case "tasks":
		return query("/tasks", true)
	case "peers":
		return query("/federation", true)
	case "metrics":
		endpoint, ok := metricsEndpoint(args[1:])
		if !ok {
			return usage()
		}
		return query(endpoint, true)
	case "activity":
		// The record of this server, or of every paired server (the default).
		path, rest := "/activity/cluster", args[1:]
		if len(rest) > 0 && (rest[0] == "local" || rest[0] == "cluster") {
			path, rest = "/activity/"+rest[0], rest[1:]
		}
		switch {
		case len(rest) == 0:
		case len(rest) == 2 && rest[0] == "--since" && plain(rest[1], 16<<10):
			path += "?" + url.Values{"since": {rest[1]}}.Encode()
		default:
			return usage()
		}
		return query(path, true)
	case "suggestions":
		// Removal suggestions from linked servers (D-066); read-only.
		if len(args) != 1 {
			return usage()
		}
		return query("/suggestions", true)
	case "remote":
		// Which remote maintenance actions this server takes (D-069); read-only.
		if len(args) != 1 {
			return usage()
		}
		return query("/remote-maintenance", true)
	case "deploy":
		// Compose deploys (D-073): whether this server takes them, and the
		// one being sent or last sent; read-only.
		if len(args) != 1 {
			return usage()
		}
		return query("/deploy", true)
	case "terminal":
		// The cluster terminal (D-074): whether linked servers may run the
		// read-only commands here, and the list of commands; read-only.
		if len(args) != 1 {
			return usage()
		}
		return query("/terminal", true)
	case "placement":
		// Placement tags and workload rules (D-067); read-only.
		if len(args) != 1 {
			return usage()
		}
		return query("/placement", true)
	case "storage":
		// Disk health and parity of this server, or of every paired server.
		switch {
		case len(args) == 1:
			return query("/storage/cluster", true)
		case len(args) == 2 && (args[1] == "local" || args[1] == "cluster"):
			return query("/storage/"+args[1], true)
		}
		return usage()
	case "pairing":
		if len(args) != 1 {
			return usage()
		}
		return query("/pairing", true)
	case "alerts":
		// The notification settings and what is raised now (read-only).
		if len(args) != 1 {
			return usage()
		}
		return query("/alerts", true)
	case "discovered":
		if len(args) == 2 && args[1] == "servers" {
			return query("/discovery/servers", true)
		}
		// "discovered refresh" also asks the other servers to announce now.
		if len(args) == 2 && args[1] == "refresh" {
			return post("/discovery/query")
		}
		if len(args) != 1 {
			return usage()
		}
		return query("/discovery", true)
	case "status":
		fs := flag.NewFlagSet("status", flag.ContinueOnError)
		strict := fs.Bool("strict", false, "exit non-zero when the agent is not reachable")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return query("/health", *strict)
	default:
		return usage()
	}
}

func usage() int {
	fmt.Fprintln(os.Stderr, "usage: nodecontrol-ctl status [--strict] | peers | discovered [refresh|servers] | pairing | workloads | tasks | metrics local|cluster|node ID [--since CURSOR] [--res fine|coarse] [--current] | activity [local|cluster] [--since CURSOR] | storage [local|cluster] | suggestions | placement | remote | deploy | terminal | alerts | version")
	return 2
}

// metricsEndpoint turns "metrics ..." arguments into the agent's local
// route. Everything is read-only; the cursor is opaque text the page got
// from an earlier answer.
func metricsEndpoint(args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	path := "/metrics/" + args[0]
	rest := args[1:]
	switch args[0] {
	case "local", "cluster":
	case "node":
		if len(rest) == 0 || !plain(rest[0], 64) {
			return "", false
		}
		path, rest = path+"/"+rest[0], rest[1:]
	default:
		return "", false
	}
	q := url.Values{}
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == "--current" && args[0] != "local":
			q.Set("current", "1")
		case rest[i] == "--res" && i+1 < len(rest) && (rest[i+1] == "fine" || rest[i+1] == "coarse" || rest[i+1] == "5m" || rest[i+1] == "1h"):
			i++
			q.Set("res", rest[i])
		case rest[i] == "--since" && i+1 < len(rest) && args[0] != "local" && plain(rest[i+1], 16<<10):
			i++
			q.Set("since", rest[i])
		default:
			return "", false
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path, true
}

// plain accepts base64url text and node IDs: letters, digits, "-" and "_".
func plain(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func post(endpoint string) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nodecontrol-ctl:", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := health.Request(ctx, cfg.SocketPath(), "POST", endpoint, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "nodecontrol-ctl:", err)
		return 1
	}
	fmt.Println(strings.TrimSpace(string(out)))
	return 0
}

// stoppedReport is what "status" prints when the agent does not answer. It
// reads the MOS release file itself, because the usual reason on an otherwise
// healthy server is a MOS version this plugin version does not support: the
// hooks then refuse to start the agent, and the page can only say why if this
// command tells it (OL-038).
func stoppedReport(cfg *config.Config, cause error) []byte {
	out := map[string]any{
		"status":         "stopped",
		"plugin_version": version.Version,
		"error":          "agent not reachable: " + cause.Error(),
		"mos_supported":  mos.SupportedList(),
	}
	if have, err := mos.ReadRelease(cfg.MOSReleasePath); err == nil && len(have) <= 64 {
		out["mos_version"], out["mos_compatible"] = have, mos.Compatible(have)
	}
	b, _ := json.Marshal(out)
	return b
}

func query(endpoint string, strict bool) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nodecontrol-ctl:", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := health.QueryPath(ctx, cfg.SocketPath(), endpoint)
	if err == nil {
		fmt.Println(strings.TrimSpace(string(out)))
		return 0
	}

	if endpoint != "/health" {
		fmt.Fprintln(os.Stderr, "nodecontrol-ctl:", err)
		return 1
	}

	fmt.Println(string(stoppedReport(cfg, err)))
	if strict {
		return 1
	}
	return 0
}
