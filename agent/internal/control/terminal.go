package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

// The cluster terminal (OL-056, D-074): a fixed set of named, read-only
// commands, each mapped on the receiving server to code that reads. No text
// typed on one server is ever run on another.

const (
	TerminalFile   = "terminal-allowed.json"
	maxOutput      = 4 << 10
	terminalWait   = 6 * time.Second
	terminalSpacer = time.Second
)

// Commands are the names a terminal request may carry, in the order the
// page shows them, with what each one shows.
var Commands = []TerminalCommand{
	{"status", "host name, health, MOS and MOS NodeControl versions"},
	{"versions", "MOS and MOS NodeControl versions"},
	{"uptime", "time since boot and load"},
	{"memory", "memory in use and available"},
	{"pools", "the pool MOS NodeControl uses and its space"},
	{"disks", "disks MOS's smartd reports, with temperature and error counts"},
	{"workloads", "workloads MOS lists, with their state"},
	{"tasks", "whether a MOS NodeControl task is queued or running"},
	{"log", "the newest 20 entries of MOS NodeControl's activity record"},
}

type TerminalCommand struct {
	Name  string `json:"name"`
	Shows string `json:"shows"`
}

type terminalFile struct {
	Version int  `json:"version"`
	Allowed bool `json:"allowed"`
}

type terminalRequest struct {
	Command string `json:"command"`
}

type terminalAnswer struct {
	Output string `json:"output"`
}

// TerminalResult is one server's answer, for the page.
type TerminalResult struct {
	Node   string `json:"node"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

type terminalGate struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func knownCommand(name string) bool {
	for _, c := range Commands {
		if c.Name == name {
			return true
		}
	}
	return false
}

func (s *Service) terminalAllowed() bool {
	var f terminalFile
	return readJSON(filepath.Join(s.Config.StateDir, TerminalFile), 1<<10, &f) == nil && f.Allowed
}

func (s *Service) saveTerminalAllowed(on bool) error {
	tagsMu.Lock()
	defer tagsMu.Unlock()
	return writeJSON(s.Config.StateDir, TerminalFile, terminalFile{Version: 1, Allowed: on})
}

// ServeTerminal answers GET /terminal on the local socket.
func (s *Service) ServeTerminal(w http.ResponseWriter, _ *http.Request) {
	write(w, map[string]any{"allowed": s.terminalAllowed(), "commands": Commands}, nil)
}

// printable keeps output to plain text: no control characters but newlines,
// at most maxOutput bytes.
func printable(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r == '\n' || (unicode.IsPrint(r) && r != unicode.ReplacementChar) {
			if b.Len()+len(string(r)) > maxOutput-len("\n(cut)") {
				b.WriteString("\n(cut)")
				break
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// receiveTerminal runs one named command for a linked server.
func (s *Service) receiveTerminal(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var q terminalRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || !knownCommand(q.Command) {
		http.Error(w, "unknown command", http.StatusBadRequest)
		return
	}
	if !s.terminalAllowed() {
		http.Error(w, "read-only commands from linked servers are off on this server", http.StatusForbidden)
		return
	}
	g := &s.terminal
	g.mu.Lock()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if t, ok := g.last[actor]; ok && time.Since(t) < terminalSpacer {
		g.mu.Unlock()
		http.Error(w, "at most one command a second from each server", http.StatusTooManyRequests)
		return
	}
	g.last[actor] = time.Now()
	g.mu.Unlock()
	s.audit(audit.TerminalReceived, audit.Peer, actor, q.Command)
	write(w, terminalAnswer{Output: printable(s.runCommand(r.Context(), q.Command))}, nil)
}

func mibText(b uint64) string { return strconv.FormatUint(b>>20, 10) + " MiB" }

// runCommand is the only code a terminal request reaches.
func (s *Service) runCommand(ctx context.Context, name string) string {
	var node federation.Node
	if s.Federation != nil {
		node, _ = s.Federation.LocalNode(ctx)
	}
	version := func() string {
		mosVersion := "unknown"
		if node.MOSVersion != nil {
			mosVersion = *node.MOSVersion
		}
		return "MOS " + mosVersion + "\nMOS NodeControl " + node.PluginVersion
	}
	switch name {
	case "status":
		return "host " + node.Hostname + "\nhealth " + node.Status + "\n" + version()
	case "versions":
		return version()
	case "uptime":
		raw, err := readSmall(filepath.Join(s.root(s.hooks().proc, "/proc"), "uptime"), 256)
		f := strings.Fields(string(raw))
		if err != nil || len(f) == 0 {
			return "uptime could not be read"
		}
		secs, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return "uptime could not be read"
		}
		d := time.Duration(secs) * time.Second
		out := fmt.Sprintf("up %dd %dh %dm", int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60)
		if node.Resources.Load1 != nil {
			out += fmt.Sprintf("\nload %.2f on %d CPUs", *node.Resources.Load1, node.Resources.LogicalCPUs)
		}
		return out
	case "memory":
		m := node.Resources
		if m.MemoryTotal == nil || m.MemoryAvail == nil {
			return "memory could not be read"
		}
		return "total " + mibText(*m.MemoryTotal) + "\navailable " + mibText(*m.MemoryAvail) + "\nin use " + mibText(*m.MemoryTotal-min(*m.MemoryAvail, *m.MemoryTotal))
	case "pools":
		if node.PoolName == nil {
			return "no pool selected for MOS NodeControl"
		}
		out := "pool " + *node.PoolName
		if node.PoolSpace != nil {
			out += "\ntotal " + mibText(node.PoolSpace.Total) + "\navailable " + mibText(node.PoolSpace.Available)
		}
		return out
	case "disks":
		if s.Storage == nil {
			return "disk health is not available"
		}
		a := storage.Clean(s.Storage())
		if len(a.Disks) == 0 {
			return "no disks reported (smart: " + a.SMART + ")"
		}
		lines := []string{}
		for _, d := range a.Disks {
			line := d.Name + " " + d.Model
			if d.TempC != nil {
				line += fmt.Sprintf(" · %d °C", *d.TempC)
			}
			for label, v := range map[string]*uint64{"reallocated": d.Reallocated, "pending": d.Pending, "uncorrectable": d.Uncorrectable} {
				if v != nil && *v > 0 {
					line += fmt.Sprintf(" · %s %d", label, *v)
				}
			}
			lines = append(lines, strings.TrimSpace(line))
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n")
	case "workloads":
		if node.Workloads.Status != "ok" {
			return "the workload list could not be read (" + node.Workloads.Status + ")"
		}
		if len(node.Workloads.Items) == 0 {
			return "no workloads"
		}
		lines := []string{}
		for _, w := range node.Workloads.Items {
			lines = append(lines, w.Kind+"/"+w.Name+" "+w.State)
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n")
	case "tasks":
		if s.Jobs == nil {
			return "tasks could not be read"
		}
		busy, err := s.Jobs.Busy()
		if err != nil {
			return "tasks could not be read"
		}
		if busy {
			return "a task is queued or running"
		}
		return "no task queued or running"
	case "log":
		if s.Activity == nil {
			return "the activity record is not available"
		}
		entries := s.Activity(20)
		if len(entries) == 0 {
			return "the activity record is empty"
		}
		lines := []string{}
		for _, e := range entries {
			lines = append(lines, strings.Join(strings.Fields(strings.Join([]string{e.Time, e.Kind, e.Actor, e.Subject, e.Detail}, " ")), " "))
		}
		return strings.Join(lines, "\n")
	}
	return "unknown command"
}

// sendTerminal is the sealed administrator action: one named command, to
// one linked server or to all, each answered under its name.
func (s *Service) sendTerminal(ctx context.Context, command string, nodes []string) ([]TerminalResult, error) {
	if !knownCommand(command) {
		return nil, errors.New("choose one of the listed commands")
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return nil, err
	}
	linked := map[string]bool{}
	all := []string{}
	for _, p := range peers {
		linked[p.NodeID] = true
		all = append(all, p.NodeID)
	}
	sort.Strings(all)
	if len(nodes) == 0 {
		nodes = all
	}
	list := []string{}
	seen := map[string]bool{}
	for _, n := range nodes {
		if !linked[n] {
			return nil, errors.New("choose linked servers only")
		}
		if !seen[n] {
			seen[n] = true
			list = append(list, n)
		}
	}
	if len(list) == 0 {
		return nil, errors.New("no server is linked to this one")
	}
	out := make([]TerminalResult, len(list))
	ctx, cancel := context.WithTimeout(ctx, terminalWait)
	defer cancel()
	var wg sync.WaitGroup
	for i, n := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var a terminalAnswer
			out[i].Node = n
			if err := s.rpc(ctx, n, "terminal", terminalRequest{Command: command}, &a); err != nil {
				out[i].Error = auditSafe(err.Error())
				return
			}
			out[i].Output = printable(a.Output)
		}()
	}
	wg.Wait()
	for _, r := range out {
		detail := command + " answered"
		if r.Error != "" {
			detail = command + " not answered"
		}
		s.audit(audit.TerminalSent, audit.Administrator, r.Node, detail)
	}
	return out, nil
}
