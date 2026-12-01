package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
)

func registerProfile(args []string) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	var p control.Profile
	var peers, cpu string
	var memory, archive, expanded uint64
	fs.StringVar(&p.ID, "id", "", "shared workload UUID")
	fs.StringVar(&peers, "peers", "", "approved peer node UUIDs separated by commas")
	fs.StringVar(&p.Kind, "kind", "lxc", "lxc or compose")
	fs.StringVar(&p.Name, "name", "", "local workload name")
	fs.StringVar(&p.Definition, "definition", "", "canonical local runtime definition path")
	fs.StringVar(&p.Template, "template", "", "approved local template inside stateDir")
	fs.StringVar(&p.Data, "data", "", "canonical rootfs or bind data directory on logPool")
	fs.StringVar(&p.Guest.Network, "network", "", "required local network interface")
	fs.StringVar(&p.Guest.MAC, "mac", "", "pinned local LXC MAC")
	fs.StringVar(&cpu, "cpu", "", "required CPU flags separated by commas")
	fs.Uint64Var(&memory, "memory-mib", 0, "workload memory requirement")
	fs.Uint64Var(&archive, "archive-mib", 0, "maximum compressed archive")
	fs.Uint64Var(&expanded, "expanded-mib", 0, "maximum expanded logical size")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 || memory == 0 || archive == 0 || expanded == 0 || memory > 1<<36 || archive > 1<<36 || expanded > 1<<36 {
		return errors.New("provide valid memory and archive budgets in MiB; see register -h")
	}
	p.Peers = strings.Split(peers, ",")
	g := &p.Guest
	g.ID = p.ID
	g.Name = p.Name
	g.Kind = p.Kind
	g.Architecture = runtime.GOARCH
	g.Memory = memory << 20
	g.Archive = archive << 20
	g.Expanded = expanded << 20
	g.Features = []string{}
	g.RequiredCPU = []string{}
	if cpu != "" {
		g.RequiredCPU = strings.Split(cpu, ",")
	}
	if p.Kind == "lxc" {
		g.Privileged = true
		g.Backing = "directory"
	} else if p.Kind == "compose" {
		g.VolumeMappingsVerified = true
	} else {
		return errors.New("unsupported workload kind")
	}
	return postProfile(p)
}
func postProfile(p control.Profile) error {
	cfg, e := config.Load(os.Getenv)
	if e != nil {
		return e
	}
	data, e := json.Marshal(p)
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, e := health.RequestBody(ctx, cfg.SocketPath(), "POST", "/profiles", "", bytes.NewReader(data))
	if e == nil {
		fmt.Print(string(out))
	}
	return e
}
