// The MOS plugin runner accepts command-line arguments. Only ciphertext is
// passed through it, so local process listings never contain a MOS session.
package control

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

var wire = base64.RawURLEncoding

type challenge struct {
	key     *ecdh.PrivateKey
	expires time.Time
}
type challenges struct {
	mu      sync.Mutex
	pending map[string]challenge
}

func (s *Service) Challenge(w http.ResponseWriter, _ *http.Request) {
	c := &s.desktop
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.pending == nil {
		c.pending = make(map[string]challenge)
	}
	for k, v := range c.pending {
		if !now.Before(v.expires) {
			delete(c.pending, k)
		}
	}
	if len(c.pending) >= 128 {
		http.Error(w, "Too many pending requests. Retry in a minute.", 429)
		return
	}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		write(w, nil, err)
		return
	}
	public := wire.EncodeToString(key.PublicKey().Bytes())
	c.pending[public] = challenge{key, now.Add(time.Minute)}
	write(w, public, nil)
}

type sealed struct{ Server, Client, IV, Data string }
type desktopRequest struct {
	Host      *hostRequest    `json:"host,omitempty"`
	VMStorage *vmStorageQuery `json:"vm_storage,omitempty"`
	Return    *returnRequest
	Storage   *poolApproval
	Bridge    *bridgeChange
	VM        *vmRequest
	Address   string
	Token     string
	Action    string
	Pin       string
	ID        string
	Endpoint  string
	Targets   []federation.PairTarget
	Access    *federation.LinkAccess
	Invite    string
	Command   Command
	Alerts    *alerts.Settings
	// Minutes is the period of the automatic pairing lock (pair-autolock).
	Minutes *int
	// Tell: with remove, also send a removal notice to the other linked
	// servers (D-066).
	Tell bool
	// Placement tags and rules (D-067): tags-set takes Tags; rule-set takes
	// Ref ("kind/name"), Needs and Avoid.
	Tags  []string
	Ref   string
	Needs []string
	Avoid []string
	// Remote maintenance (D-069): remote-allow takes Allow; remote-send
	// takes Remote.
	Allow  *RemoteAllowed
	Remote *RemoteSend
	// Compose deploy (D-073): deploy-allow takes On; deploy-send takes
	// Deploy.
	On     bool
	Deploy *DeploySend
	// Cluster terminal (D-074): terminal-allow takes On; terminal takes
	// Terminal (the command name) and Nodes (none: every linked server).
	Terminal string
	Nodes    []string
	// Auto: with enable, the page enabled workload controls by itself
	// because the saved choice was on (D-081).
	Auto bool
}

// DeploySend is one Compose deploy an administrator sends from the page.
type DeploySend struct {
	Nodes []string
	Name  string
	YAML  string
	Start bool
}

// RemoteSend is one remote action an administrator sends from the page.
type RemoteSend struct {
	Node    string
	Action  string
	Version string
	Running int
}

func (c *challenges) open(packet sealed) (desktopRequest, error) {
	bad := errors.New("request expired or invalid; retry from the plugin")
	c.mu.Lock()
	ch, ok := c.pending[packet.Server]
	delete(c.pending, packet.Server)
	c.mu.Unlock()
	var req desktopRequest
	if !ok || !time.Now().Before(ch.expires) {
		return req, bad
	}
	pub, err := wire.DecodeString(packet.Client)
	if err != nil {
		return req, bad
	}
	peer, err := ecdh.P256().NewPublicKey(pub)
	if err != nil {
		return req, bad
	}
	secret, err := ch.key.ECDH(peer)
	if err != nil {
		return req, bad
	}
	key := sha256.Sum256(secret)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return req, bad
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return req, bad
	}
	iv, err := wire.DecodeString(packet.IV)
	if err != nil || len(iv) != aead.NonceSize() {
		return req, bad
	}
	data, err := wire.DecodeString(packet.Data)
	if err != nil {
		return req, bad
	}
	clear, err := aead.Open(nil, iv, data, nil)
	if err != nil || decode(bytes.NewReader(clear), &req) != nil {
		return req, bad
	}
	return req, nil
}
func (s *Service) Desktop(w http.ResponseWriter, r *http.Request) {
	var packet sealed
	if err := decode(http.MaxBytesReader(w, r.Body, 32768), &packet); err != nil {
		write(w, nil, err)
		return
	}
	req, err := s.desktop.open(packet)
	if err != nil {
		write(w, nil, err)
		return
	}
	if s.Config.NeedsPoolSetup && (req.Action == "pools" || req.Action == "pool") {
		v, e := mos.ReadRelease(s.Config.MOSReleasePath)
		if e != nil || !mos.Compatible(v) {
			write(w, nil, errors.New("a supported MOS release is required"))
			return
		}
	} else if err = s.ready(); err != nil {
		write(w, nil, err)
		return
	}
	actor, err := s.Federation.Inventory.VerifyAdministrator(r.Context(), req.Token)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	switch req.Action {
	case "host-options", "host-preview", "host-approve", "host-initialize", "host-inspect", "host-cancel":
		s.hostDesktop(w, r, actor, req)
		return
	case "return-check", "return-approve", "return-cancel":
		s.returnDesktop(w, r, actor, req)
		return
	case "lxc-pool-check", "lxc-pool-approve":
		s.poolDesktop(w, r, actor, req)
		return
	case "bridge-list", "bridge-set":
		s.bridgeDesktop(w, req)
		return
	case "access-list", "access-set", "access-suspend":
		s.desktopAccess(w, req)
		return
	case "docker-check":
		s.dockerDesktop(w, r, actor, req)
		return
	case "vm-list", "vm-compare", "vm-storage":
		s.vmDesktop(w, r, req)
		return
	case "pools":
		pools, err := s.setupPools()
		write(w, pools, err)
		return
	case "pool":
		err = s.firstPool(req.Address)
		write(w, err == nil, err)
		if err == nil && s.ReloadConfig != nil {
			s.ReloadConfig()
		}
		return
	case "addresses":
		choices, err := s.Federation.Net.Endpoints()
		write(w, map[string]any{"selected": federation.ListenAddress(s.Config.StateDir, s.Config.PeerListen), "choices": choices}, err)
		return
	case "address":
		err = s.Federation.Net.SelectAddress(s.Config.StateDir, req.Address, s.Config.PeerListen)
		if err == nil && s.ReloadPeers != nil {
			s.ReloadPeers() // the listener and discovery follow the address
		}
	case "pair", "pair-selected", "pair-approve", "pair-decline", "pair-cancel", "pair-lock", "pair-unlock", "scan":
		s.pairing(w, r, req)
		return
	case "discover":
		err = s.Federation.Inventory.UseSession(req.Token)
	case "enable":
		// Auto: the page enables by itself because the saved choice is on
		// (D-081). After Lock the choice is off, and such a request is
		// refused here too, whatever the page does.
		if req.Auto && !s.ControlsWanted() {
			err = errors.New("workload controls were locked on this server; choose Enable workload controls to turn them on")
		} else if s.Federation.Inventory.Read(r.Context()).Status != "ok" {
			err = errors.New("finish workload discovery on this server first")
		} else {
			err = s.Write.UseSession(req.Token)
		}
		if err == nil {
			detail := ""
			if req.Auto {
				detail = controlsAutomatic
			}
			s.audit(audit.ControlsEnabled, audit.Administrator, "", detail)
			if e := s.saveControlsWanted(true); e != nil {
				err = fmt.Errorf("Workload controls are on, but the choice could not be saved on this server (%v): after the next agent restart they stay off until enabled again.", e)
			}
		}
	case "lock":
		s.Write.Forget()
		s.audit(audit.ControlsDisabled, audit.Administrator, "", "")
		if e := s.saveControlsWanted(false); e != nil {
			err = fmt.Errorf("Workload controls are locked now, but the choice could not be saved on this server (%v): the page may turn them on again when an administrator opens it. Choose Lock workload controls again.", e)
		}
	case "command":
		b, _ := json.Marshal(req.Command)
		sub, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, "/control", bytes.NewReader(b))
		s.command(actor, true, w, sub)
		return
	case "invite":
		packet, err := federation.Invite(s.Config.StateDir, federation.ListenAddress(s.Config.StateDir, s.Config.PeerListen), req.Pin, time.Now())
		write(w, packet, err)
		return
	case "pair-autolock":
		// The automatic pairing lock (D-039): this process's own setting,
		// never the network process's.
		if req.Minutes == nil {
			err = errors.New("the period of the automatic pairing lock is missing from the request")
		} else if err = federation.SetAutoLock(s.Config.StateDir, *req.Minutes, time.Now()); err == nil {
			detail := "off"
			if *req.Minutes != 0 {
				detail = strconv.Itoa(*req.Minutes) + " minutes"
			}
			s.audit(audit.PairingAutoLock, audit.Administrator, "", detail)
		}
	case "alerts-save":
		if req.Alerts == nil || s.SaveAlerts == nil {
			err = errors.New("the notification settings are missing from the request")
		} else {
			err = s.SaveAlerts(*req.Alerts)
		}
	case "alerts-test":
		if s.TestAlert == nil {
			err = errors.New("notifications are not available")
		} else if e := s.TestAlert(); e != nil {
			err = fmt.Errorf("MOS did not take the notification (%v). Check that MOS notifications work on this server.", e)
		}
	case "accept":
		err = federation.AcceptMatching(s.Config.StateDir, req.Pin, req.Invite, time.Now())
	case "remove":
		peers, e := federation.Peers(s.Config.StateDir)
		if e != nil {
			write(w, nil, e)
			return
		}
		var remote bool
		peer, known := peers[req.Pin]
		if known {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			_ = s.rpc(ctx, peer.NodeID, "disconnect", struct{}{}, &remote)
			cancel()
		}
		err = federation.Revoke(s.Config.StateDir, req.Pin)
		if err == nil {
			s.audit(audit.PeerRemoved, audit.Administrator, req.Pin, "here")
			s.dropSuggestions(req.Pin, "")
		}
		out := map[string]any{"local": err == nil, "remote": remote}
		if err == nil && known && req.Tell {
			out["told"] = s.tellRemoval(r.Context(), peer)
		}
		if err == nil && s.ReloadPeers != nil {
			s.ReloadPeers()
		}
		write(w, out, err)
		return
	case "wake":
		if err = s.wake(r.Context(), req.ID); err == nil {
			write(w, map[string]any{"sent": true}, nil)
			return
		}
	case "terminal-allow":
		if err = s.saveTerminalAllowed(req.On); err == nil {
			words := "read-only commands from linked servers off"
			if req.On {
				words = "read-only commands from linked servers on"
			}
			s.audit(audit.TerminalAllowed, audit.Administrator, "", words)
		}
	case "terminal":
		answer, e := s.sendTerminal(r.Context(), req.Terminal, req.Nodes)
		write(w, answer, e)
		return
	case "deploy-allow":
		if err = s.saveDeployAllowed(req.On); err == nil {
			words := "deploys from linked servers off"
			if req.On {
				words = "deploys from linked servers on"
			}
			s.audit(audit.DeployAllowed, audit.Administrator, "", words)
		}
	case "deploy-send":
		if req.Deploy == nil {
			err = errors.New("the deploy is missing from the request")
		} else if err = s.sendDeploy(req.Deploy.Nodes, req.Deploy.Name, req.Deploy.YAML, req.Deploy.Start); err == nil {
			write(w, map[string]any{"sending": true}, nil)
			return
		}
	case "remote-allow":
		if req.Allow == nil {
			err = errors.New("the remote maintenance settings are missing from the request")
		} else if err = s.saveRemote(*req.Allow); err == nil {
			s.audit(audit.RemoteAllowed, audit.Administrator, "", req.Allow.words())
		}
	case "remote-send":
		if req.Remote == nil {
			write(w, nil, errors.New("the remote action is missing from the request"))
			return
		}
		answer, e := s.sendRemote(r.Context(), req.Remote.Node, req.Remote.Action, req.Remote.Version, req.Remote.Running)
		write(w, answer, e)
		return
	case "tags-set":
		tags, e := s.saveTags(req.Tags)
		if e == nil {
			s.audit(audit.TagsChanged, audit.Administrator, "", auditList(tags))
		}
		write(w, map[string]any{"tags": tags}, e)
		return
	case "rule-set":
		rule, e := s.saveRule(req.Ref, req.Needs, req.Avoid)
		if e == nil {
			s.audit(audit.RuleChanged, audit.Administrator, req.Ref, shortDetail(ruleWords(rule)))
		}
		write(w, rule, e)
		return
	case "link-hints":
		hints, e := s.LinkHints(r.Context())
		write(w, hints, e)
		return
	case "suggestion-dismiss":
		if dropped := s.dropSuggestions("", req.ID); len(dropped) == 0 {
			err = errors.New("that suggestion is no longer waiting")
		} else {
			s.audit(audit.RemovalDismissed, audit.Administrator, dropped[0].Fingerprint, "")
		}
	default:
		err = errors.New("unknown plugin action")
	}
	if err == nil && req.Action == "accept" {
		s.audit(audit.PeerAdded, audit.Administrator, req.Pin, "invitation")
		if s.ReloadPeers != nil {
			s.ReloadPeers()
		}
	}
	write(w, err == nil, err)
}

// pairing handles the administrator's discovery and pairing actions. The
// protocol itself is in the federation package (docs/PAIRING.md).
func (s *Service) pairing(w http.ResponseWriter, r *http.Request, req desktopRequest) {
	if s.Network != nil {
		action := strings.TrimPrefix(req.Action, "pair-")
		if req.Action == "pair" {
			action = "request"
		}
		// 7 seconds, as without split mode: inside nodecontrol-ctl's 9 and
		// MOS's 10, so the page gets this answer (platform review F5).
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		out, err := s.Network.Pair(ctx, federation.PairAction{
			Action: action, ID: req.ID, Address: req.Address, Pin: req.Pin, Endpoint: req.Endpoint, Targets: req.Targets,
		})
		write(w, out, err)
		return
	}
	pair, found := s.Federation.Pair, s.Federation.Discovery
	if pair == nil || found == nil {
		write(w, nil, errors.New("pairing is not available on this server"))
		return
	}
	switch req.Action {
	case "pair":
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		view, err := pair.Request(ctx, req.Pin, req.Endpoint, req.Address)
		write(w, view, err)
	case "pair-selected":
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		result, err := s.Federation.PairSelected(ctx, req.Targets)
		write(w, result, err)
	case "pair-lock", "pair-unlock":
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		err := pair.SetLocked(ctx, req.Action == "pair-lock")
		write(w, err == nil, err)
	case "pair-approve":
		err := pair.Approve(req.ID)
		write(w, err == nil, err)
	case "pair-decline":
		err := pair.Decline(req.ID)
		write(w, err == nil, err)
	case "pair-cancel":
		err := pair.Cancel(r.Context(), req.ID)
		write(w, err == nil, err)
	case "scan":
		err := found.StartScan()
		write(w, err == nil, err)
	}
}
