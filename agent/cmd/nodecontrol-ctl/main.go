// Command nodecontrol-ctl is the small command the plugin page calls through
// MOS's plugin query API (it is installed into /usr/bin/plugins/).
//
//	nodecontrol-ctl status [--strict]   print the agent's health JSON
//	nodecontrol-ctl version             print the version
//
// The query API discards stdout when a command exits non-zero, so "status"
// exits 0 even when the agent is not running and prints a JSON document with
// "status": "stopped" instead. Scripts that want a failing exit code use
// --strict.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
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
	case "version":
		fmt.Println(version.String())
		return 0
	case "workloads":
		return query("/workloads", true)
	case "tasks":
		return query("/tasks", true)
	case "peers":
		return query("/federation", true)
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
	fmt.Fprintln(os.Stderr, "usage: nodecontrol-ctl status [--strict] | peers | workloads | tasks | version")
	return 2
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
