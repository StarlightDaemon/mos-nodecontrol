package control

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// Wake-on-LAN (F-08, D-071). A server tells its linked servers the MAC
// address of its cluster interface only inside the signed links answer;
// this server keeps the last one per linked server in a root-only file.
// Waking starts no workload: MOS's own autostart and the start gate apply
// as at any boot.

const (
	MACsFile    = "peer-macs.json"
	wakeOffline = time.Minute
	wakeEvery   = 30 * time.Second
)

type macsFile struct {
	Version int               `json:"version"`
	MACs    map[string]string `json:"macs"`
}

type wakeBook struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var macsMu sync.Mutex

// ownMAC is the MAC address of this server's cluster interface, "" when it
// cannot be read.
func (s *Service) ownMAC() string {
	if s.Federation == nil {
		return ""
	}
	iface := s.Federation.PrimaryInterface()
	if iface == "" || strings.ContainsAny(iface, "/.") {
		return ""
	}
	raw, err := readSmall(filepath.Join(s.root(s.hooks().net, "/sys/class/net"), iface, "address"), 64)
	if err != nil {
		return ""
	}
	mac := strings.ToLower(strings.TrimSpace(string(raw)))
	if !validMAC(mac) {
		return ""
	}
	return mac
}

func (s *Service) readMACs() map[string]string {
	var f macsFile
	if readJSON(filepath.Join(s.Config.StateDir, MACsFile), 64<<10, &f) != nil || f.MACs == nil {
		return map[string]string{}
	}
	return f.MACs
}

// rememberMACs keeps what linked servers said, for linked servers only.
func (s *Service) rememberMACs(seen map[string]string) {
	if len(seen) == 0 {
		return
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return
	}
	linked := map[string]bool{}
	for _, p := range peers {
		linked[p.NodeID] = true
	}
	macsMu.Lock()
	defer macsMu.Unlock()
	all := s.readMACs()
	changed := false
	for node := range all {
		if !linked[node] {
			delete(all, node)
			changed = true
		}
	}
	for node, mac := range seen {
		if linked[node] && validMAC(mac) && all[node] != mac {
			all[node] = mac
			changed = true
		}
	}
	if changed {
		_ = writeJSON(s.Config.StateDir, MACsFile, macsFile{Version: 1, MACs: all})
	}
}

// AwayFrom turns one observation of every linked server into how long each
// has not answered: 0 while it answers, 24 hours when it has not been seen
// since this agent started. Each call observes every server once, so a
// caller that needs several servers calls it once (CANDFIX round 2, R-03).
func AwayFrom(observe func(context.Context) ([]federation.Observation, error)) func(context.Context) (map[string]time.Duration, error) {
	return func(ctx context.Context) (map[string]time.Duration, error) {
		obs, err := observe(ctx)
		if err != nil {
			return nil, err
		}
		away := make(map[string]time.Duration, len(obs))
		for _, o := range obs {
			switch {
			case o.Reachable:
				away[o.Peer.NodeID] = 0
			case o.LastSeen == nil:
				away[o.Peer.NodeID] = 24 * time.Hour // not seen since this agent started
			default:
				away[o.Peer.NodeID] = time.Since(*o.LastSeen)
			}
		}
		return away, nil
	}
}

// wake sends one magic packet to a linked server that has been offline for
// at least a minute, at most one every 30 seconds per server.
func (s *Service) wake(ctx context.Context, node string) error {
	if s.Wake == nil || s.Away == nil {
		return errors.New("waking is not available on this server")
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return err
	}
	known := false
	for _, p := range peers {
		known = known || p.NodeID == node
	}
	if !known {
		return errors.New("that server is not linked to this one")
	}
	all, err := s.Away(ctx)
	away, ok := all[node]
	if err != nil || !ok {
		return errors.New("whether that server is offline could not be told; try again")
	}
	if away < wakeOffline {
		return errors.New("that server is not offline, or has been for less than a minute")
	}
	mac := s.readMACs()[node]
	if mac == "" {
		return errors.New("this server has not learned that server's MAC address yet: while that server answers, choose Learn wake addresses under Manage → Linked servers, then Wake works once it is off")
	}
	b := &s.wakes
	b.mu.Lock()
	if b.last == nil {
		b.last = map[string]time.Time{}
	}
	if t, ok := b.last[node]; ok && time.Since(t) < wakeEvery {
		b.mu.Unlock()
		return errors.New("a wake packet was sent to that server less than 30 seconds ago")
	}
	b.last[node] = time.Now()
	b.mu.Unlock()
	if err := s.Wake(ctx, mac); err != nil {
		s.audit(audit.WakeSent, audit.Administrator, node, auditSafe("not sent: "+err.Error()))
		return err
	}
	s.audit(audit.WakeSent, audit.Administrator, node, "packet sent")
	return nil
}
