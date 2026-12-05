// Command nodecontrol-ctl is the small command the plugin page calls through
// MOS's plugin query API (it is installed into /usr/bin/plugins/).
//
//	nodecontrol-ctl status [--strict]   print the agent's health JSON
//	nodecontrol-ctl version             print the version
//	nodecontrol-ctl discovered          servers found on the LAN and pairing state (read-only)
//	nodecontrol-ctl pairing             pairing requests in both directions (read-only)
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
	"os"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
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
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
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
	case "pairing":
		if len(args) != 1 {
			return usage()
		}
		return query("/pairing", true)
	case "discovered":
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
	fmt.Fprintln(os.Stderr, "usage: nodecontrol-ctl status [--strict] | peers | discovered [refresh] | pairing | workloads | tasks | version")
	return 2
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

	stopped, _ := json.Marshal(map[string]any{
		"status":         "stopped",
		"plugin_version": version.Version,
		"error":          "agent not reachable: " + err.Error(),
	})
	fmt.Println(string(stopped))
	if strict {
		return 1
	}
	return 0
}
