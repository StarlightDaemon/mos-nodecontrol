package federation

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"io"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// introduction is the body of POST /v1/peers/introduce. The caller is an
// enrolled peer vouching for another member of its cluster. Declined tells
// the receiver that the other server refused, so a link just made through
// this caller is taken back.
type introduction struct {
	Peer      Peer   `json:"peer"`
	PublicKey []byte `json:"public_key"`
	Hostname  string `json:"hostname,omitempty"`
	Declined  bool   `json:"declined,omitempty"`
}

func (o *Overview) peerClient(p Peer) (*http.Client, error) {
	c, err := o.tls(p.Fingerprint)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: o.dial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// KnownHostname returns the peer's host name when this process has seen
// one (its node answer or a discovery announcement), or "".
func (o *Overview) KnownHostname(p Peer) string {
	o.mu.Lock()
	row, ok := o.cache[p.Fingerprint]
	o.mu.Unlock()
	if ok && row.Node != nil && cleanHostname(row.Node.Hostname) {
		return row.Node.Hostname
	}
	if o.Discovery != nil {
		if f, ok := o.Discovery.lookup(p.Fingerprint); ok && cleanHostname(f.Hostname) {
			return f.Hostname
		}
	}
	return ""
}

// hostname returns the best known display name for a peer.
func (o *Overview) hostname(p Peer) string {
	o.mu.Lock()
	row, ok := o.cache[p.Fingerprint]
	o.mu.Unlock()
	if ok && row.Node != nil && cleanHostname(row.Node.Hostname) {
		return row.Node.Hostname
	}
	if o.Discovery != nil {
		if f, ok := o.Discovery.lookup(p.Fingerprint); ok {
			return f.Hostname
		}
	}
	if ap, err := netip.ParseAddrPort(p.Endpoint); err == nil {
		return ap.Addr().String()
	}
	return p.NodeID
}

// reach makes one enrolled request to a peer and returns its key and host
// name. It is also what tells that peer this server finished pairing.
func (o *Overview) reach(ctx context.Context, p Peer) (ed25519.PublicKey, string, error) {
	client, err := o.peerClient(p)
	if err != nil {
		return nil, "", err
	}
	one, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(one, http.MethodGet, "https://"+p.Endpoint+"/v1/node", nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	var n Node
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&n) != nil || n.NodeID != p.NodeID {
		return nil, "", errors.New("peer inventory unavailable")
	}
	_, key, _, err := peerKey(resp.TLS)
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()
	o.mu.Lock()
	o.cache[p.Fingerprint] = Observation{Peer: p, Node: &n, Reachable: true, LastSeen: &now}
	o.mu.Unlock()
	host := n.Hostname
	if !cleanHostname(host) {
		host = o.hostname(p)
	}
	return key, host, nil
}

// tell sends one introduction. It returns "accepted", "already", "noted" or
// "refused", with the receiver's key; an error means it could not be reached.
func (p *Pairing) tell(ctx context.Context, to Peer, body introduction) (string, ed25519.PublicKey, error) {
	client, err := p.o.peerClient(to)
	if err != nil {
		return "", nil, err
	}
	raw, _ := json.Marshal(body)
	one, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, reply, cs, err := exchange(one, client, http.MethodPost, "https://"+to.Endpoint+"/v1/peers/introduce", raw)
	if err != nil {
		return "", nil, err
	}
	_, key, _, err := peerKey(cs)
	if err != nil {
		return "", nil, err
	}
	var answer struct{ Result string }
	switch {
	case status == http.StatusConflict:
		return "refused", key, nil
	case status == http.StatusOK && json.Unmarshal(reply, &answer) == nil && answer.Result != "":
		return answer.Result, key, nil
	}
	return "", nil, errors.New("introduction not delivered")
}

func (p *Pairing) pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(p.RetryInterval):
		return true
	}
}

// introduce links a newly paired server with this server's other peers, in
// the background. Each link needs both ends to accept.
func (p *Pairing) introduce(newcomer Peer) {
	p.mu.Lock()
	ctx := p.ctx
	if p.stopping || ctx.Err() != nil {
		p.mu.Unlock()
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.wg.Done()
		var key ed25519.PublicKey
		var host string
		var err error
		for attempt := 0; ; attempt++ {
			if key, host, err = p.o.reach(ctx, newcomer); err == nil {
				break
			}
			if attempt+1 >= p.Retries || !p.pause(ctx) {
				return
			}
		}
		// reach above acknowledges the direct link. Sharing that server's
		// identity with anybody else requires an explicit local opt-in.
		if !p.AcceptIntroductions || p.Locked() {
			return
		}
		peers, err := Peers(p.o.dir)
		if err != nil {
			return
		}
		var others []Peer
		for _, other := range peers {
			if other.Fingerprint != newcomer.Fingerprint {
				others = append(others, other)
			}
		}
		sort.Slice(others, func(i, j int) bool { return others[i].NodeID < others[j].NodeID })
		about := introduction{Peer: Peer{NodeID: newcomer.NodeID, Fingerprint: newcomer.Fingerprint, Endpoint: newcomer.Endpoint}, PublicKey: key, Hostname: host}
		for attempt := 0; len(others) > 0 && attempt < p.Retries; attempt++ {
			if attempt > 0 && !p.pause(ctx) {
				return
			}
			var again []Peer
			for _, other := range others {
				if p.Locked() {
					return
				}
				if !p.link(ctx, other, newcomer, about) {
					again = append(again, other)
				}
			}
			others = again
		}
		p.mu.Lock()
		for _, other := range others {
			p.event("introduction", "%s could not be reached to link it with %s. When both are running, pair them directly: choose Pair next to one on the other's page.", p.o.hostname(other), host)
		}
		p.mu.Unlock()
	}()
}

// link introduces newcomer and member to each other. It reports false when a
// server could not be reached and the link should be tried again.
func (p *Pairing) link(ctx context.Context, member, newcomer Peer, aboutNew introduction) bool {
	memberHost := p.o.hostname(member)
	result, memberKey, err := p.tell(ctx, member, aboutNew)
	if err != nil {
		return false
	}
	aboutMember := introduction{Peer: Peer{NodeID: member.NodeID, Fingerprint: member.Fingerprint, Endpoint: member.Endpoint}, PublicKey: memberKey, Hostname: memberHost}
	note := func(refuser string) {
		p.mu.Lock()
		p.event("introduction", "%s did not accept an automatic link, so %s and %s are not linked. To link them, pair them directly.", refuser, memberHost, aboutNew.Hostname)
		p.mu.Unlock()
	}
	if result == "refused" {
		aboutMember.Declined = true
		_, _, _ = p.tell(ctx, newcomer, aboutMember)
		note(memberHost)
		return true
	}
	result, _, err = p.tell(ctx, newcomer, aboutMember)
	if err != nil {
		return false
	}
	if result == "refused" {
		aboutNew.Declined = true
		_, _, _ = p.tell(ctx, member, aboutNew)
		note(aboutNew.Hostname)
		return true
	}
	p.Log("introduced peers", "member", member.NodeID, "newcomer", newcomer.NodeID)
	return true
}

func (p *Pairing) handleIntroduce(w http.ResponseWriter, r *http.Request) {
	caller, _ := r.Context().Value(callerKey{}).(Peer)
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPairBody))
	var in introduction
	if err != nil || caller.Fingerprint == "" || json.Unmarshal(raw, &in) != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	self, err := p.o.keys().Public()
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	pin := sha256.Sum256(in.PublicKey)
	endpoint, parseErr := netip.ParseAddrPort(in.Peer.Endpoint)
	if len(in.PublicKey) != ed25519.PublicKeySize || hex.EncodeToString(pin[:]) != in.Peer.Fingerprint || !nodePattern.MatchString(in.Peer.NodeID) ||
		in.Peer.Fingerprint == self.Fingerprint || in.Peer.NodeID == self.NodeID || in.Peer.Fingerprint == caller.Fingerprint ||
		parseErr != nil || LANEndpoint(in.Peer.Endpoint) != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	host := in.Hostname
	if !cleanHostname(host) {
		host = endpoint.Addr().String()
	}
	via := p.o.hostname(caller)
	if in.Declined {
		removed, err := p.o.registry().RemoveIntroduced(in.Peer.Fingerprint, in.Peer.NodeID, caller.Fingerprint)
		if err != nil {
			pairFail(w, http.StatusServiceUnavailable, "not-ready")
			return
		}
		p.mu.Lock()
		p.event("introduction", "%s is in this cluster but did not accept an automatic link, so it is not linked with this server. To link them, choose Pair next to %s.", host, host)
		p.mu.Unlock()
		if removed && p.Reload != nil {
			p.Reload()
		}
		pairReply(w, map[string]string{"result": "noted"})
		return
	}
	if !p.AcceptIntroductions {
		p.mu.Lock()
		p.event("introduction", "%s offered to link this server with %s. Automatic links are turned off here (acceptIntroductions), so they are not linked. To link them, choose Pair next to %s.", via, host, host)
		p.mu.Unlock()
		p.o.audit(audit.IntroductionRefused, audit.Peer, in.Peer.Fingerprint, "introductions off")
		pairFail(w, http.StatusConflict, "introductions-off")
		return
	}
	window := p.window()
	if window == 0 {
		p.mu.Lock()
		p.event("introduction", "%s offered to link this server with %s. Pairing is locked here, so they are not linked. To link them, choose Unlock pairing, then Pair next to %s.", via, host, host)
		p.mu.Unlock()
		p.o.audit(audit.IntroductionRefused, audit.Peer, in.Peer.Fingerprint, "pairing locked")
		pairFail(w, http.StatusConflict, "locked")
		return
	}
	local, err := netip.ParseAddrPort(p.o.Address())
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	if _, prefix, err := p.o.Net.Subnet(local.Addr()); err != nil || !prefix.Contains(endpoint.Addr()) {
		pairFail(w, http.StatusConflict, "rejected")
		return
	}
	if reason := p.confirmIntroduced(r.Context(), in.Peer); reason != "" {
		p.mu.Lock()
		p.event("introduction", "%s offered to link this server with %s, but that server did not confirm its server ID and key itself (%s), so they are not linked. To link them, choose Pair next to %s.", via, host, reason, host)
		p.mu.Unlock()
		p.o.audit(audit.IntroductionRefused, audit.Peer, in.Peer.Fingerprint, "identity not confirmed")
		p.Log("introduction refused", "node_id", in.Peer.NodeID, "fingerprint", in.Peer.Fingerprint, "introduced_by", caller.Fingerprint, "reason", reason)
		pairFail(w, http.StatusConflict, "unconfirmed")
		return
	}
	result := "accepted"
	already, err := p.o.registry().AddIntroduced(Peer{NodeID: in.Peer.NodeID, Fingerprint: in.Peer.Fingerprint, Endpoint: in.Peer.Endpoint,
		IntroducedBy: caller.Fingerprint, Added: p.Now().Unix()}, window)
	if already {
		result = "already"
	}
	if err != nil {
		if errors.Is(err, ErrDirectRequired) {
			p.mu.Lock()
			p.event("introduction", "To link with %s again, choose Pair and compare the codes on both servers. An introduction cannot restore a removed link.", host)
			p.mu.Unlock()
			p.o.audit(audit.IntroductionRefused, audit.Peer, in.Peer.Fingerprint, "direct pairing required")
		}
		pairFail(w, http.StatusConflict, "rejected")
		return
	}
	if result == "accepted" {
		p.mu.Lock()
		p.event("introduction", "Linked with %s automatically. It was added via %s.", host, via)
		p.mu.Unlock()
		p.Log("peer added by introduction", "node_id", in.Peer.NodeID, "fingerprint", in.Peer.Fingerprint, "introduced_by", caller.Fingerprint)
		if p.Reload != nil {
			p.Reload()
		}
	}
	pairReply(w, map[string]string{"result": result})
}

// confirmTimeout bounds the receiver's own check of an introduced server. It
// stays below the introducer's five seconds for the whole introduction.
const confirmTimeout = 3 * time.Second

// confirmIntroduced checks an introduced server with that server itself
// before its node ID is tied to its key here. The introducer's word alone is
// not enough, because node IDs are not derived from keys: a server it
// introduces must answer at the introduced address, over TLS pinned to the
// introduced key, with a certificate and a signed announcement that both name
// the introduced node ID and address. Nothing else known here may contradict
// it: no enrolled server at that address, and no announcement heard on the
// network for that node ID under another key. It returns "" when confirmed,
// otherwise a short reason. A key that is already enrolled here is not
// checked again: nothing new would be tied to it.
func (p *Pairing) confirmIntroduced(ctx context.Context, in Peer) string {
	peers, err := Peers(p.o.dir)
	if err != nil {
		return "the list of linked servers cannot be read"
	}
	if _, enrolled := peers[in.Fingerprint]; enrolled {
		return ""
	}
	addr := netip.MustParseAddrPort(in.Endpoint).Addr()
	for _, other := range peers {
		if ap, err := netip.ParseAddrPort(other.Endpoint); err == nil && ap.Addr() == addr {
			return "its address belongs to a server already linked here"
		}
	}
	if d := p.o.Discovery; d != nil {
		for _, f := range d.List() {
			if f.NodeID == in.NodeID && f.Fingerprint != in.Fingerprint {
				return "another server announces that server ID with a different key"
			}
		}
	}
	one, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	found, name, err := p.o.helloName(one, in.Endpoint, in.Fingerprint, confirmTimeout)
	switch {
	case errors.Is(err, errLocked):
		return "pairing is locked on the proposed server"
	case err != nil:
		return "it did not answer with the introduced key"
	case found.Fingerprint != in.Fingerprint || found.NodeID != in.NodeID || name != in.NodeID:
		return "it answered with another server ID"
	case found.Endpoint != in.Endpoint:
		return "it answered with another address"
	}
	return ""
}

// ServerView is one row of "Servers on this network".
type ServerView struct {
	Found
	// State is paired, not_paired, waiting, requested, key_changed, clock or incompatible.
	State     string `json:"state"`
	Code      string `json:"code,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// State combines unverified LAN advertisements with local, short-lived
// comparison codes. Never broadcast this page response or log its body.
type State struct {
	ClusterAddress      string          `json:"cluster_address"`
	Choices             []string        `json:"choices"`
	Discovery           DiscoveryStatus `json:"discovery"`
	Scan                ScanStatus      `json:"scan"`
	Servers             []ServerView    `json:"servers"`
	Requests            []RequestView   `json:"requests"`
	Outgoing            []OutgoingView  `json:"outgoing"`
	Events              []Event         `json:"events"`
	AcceptIntroductions bool            `json:"accept_introductions"`
	// PairingLocked: this server refuses pairing requests and introductions.
	PairingLocked        bool   `json:"pairing_locked"`
	PairingUntil         string `json:"pairing_until,omitempty"`
	PairingSecondsLeft   *int64 `json:"pairing_seconds_left,omitempty"`
	PairingWindowMinutes int    `json:"pairing_window_minutes,omitempty"`
	// LongCode: this server asks for the 10-digit pairing code.
	LongCode bool `json:"long_code"`
}

func major(v string) string { m, _, _ := strings.Cut(v, "."); return m }

// State assembles the discovery and pairing view.
func (o *Overview) State(pluginVersion string) State {
	return o.discoveryView(pluginVersion, true)
}

type ServerList struct {
	Servers []ServerView `json:"servers"`
}

// DiscoveredServers never reads local pairing requests. Use it for pages
// that only need the list. Only State reports the pairing settings.
func (o *Overview) DiscoveredServers(pluginVersion string) ServerList {
	return ServerList{Servers: o.discoveryView(pluginVersion, false).Servers}
}

func (o *Overview) discoveryView(pluginVersion string, comparisons bool) State {
	s := State{ClusterAddress: o.Address(), Choices: []string{}, Servers: []ServerView{}, Requests: []RequestView{}, Outgoing: []OutgoingView{}, Events: []Event{}}
	peers, _ := Peers(o.dir)
	// The address can be changed until the first pairing, so offer the
	// choices until then.
	if s.ClusterAddress == "" || len(peers) == 0 {
		if choices, err := o.Net.Endpoints(); err == nil {
			s.Choices = choices
		}
	}
	if comparisons && o.Pair != nil {
		var window int64
		s.Requests, s.Outgoing, s.Events, window = o.Pair.view()
		s.AcceptIntroductions = o.Pair.AcceptIntroductions
		s.LongCode = o.Pair.LongCode
		s.PairingWindowMinutes = int(enrollmentWindow / time.Minute)
		s.PairingLocked = window == 0
		if window != 0 {
			end := time.Unix(0, window)
			// A browser clock may differ. Supply a conservative relative
			// lifetime for hiding expired comparisons between refreshes.
			left := max(int64(0), int64(time.Until(end)/time.Second))
			s.PairingSecondsLeft = &left
			s.PairingUntil = end.UTC().Format(time.RFC3339)
		}
	}
	if o.Discovery == nil {
		s.Discovery.State = "off"
		return s
	}
	s.Discovery, s.Scan = o.Discovery.Status(), o.Discovery.ScanStatus()
	enrolledIDs := map[string]string{}
	for pin, p := range peers {
		enrolledIDs[p.NodeID] = pin
	}
	found := o.Discovery.List()
	keys := map[string]int{}
	for _, f := range found {
		keys[f.NodeID]++
	}
	for _, f := range found {
		row := ServerView{Found: f, State: "not_paired"}
		_, enrolled := peers[f.Fingerprint]
		switch pin, known := enrolledIDs[f.NodeID]; {
		case enrolled:
			row.State = "paired"
		case keys[f.NodeID] > 1 || (known && pin != f.Fingerprint):
			row.State = "key_changed"
		case f.ClockDiffers:
			row.State = "clock"
		case major(f.PluginVersion) != major(pluginVersion):
			row.State = "incompatible"
		}
		if row.State == "not_paired" {
			for _, out := range s.Outgoing {
				if out.Fingerprint == f.Fingerprint {
					row.State, row.Code, row.RequestID = "waiting", out.Code, out.ID
				}
			}
			for _, in := range s.Requests {
				if in.Fingerprint == f.Fingerprint && in.State == "pending" {
					row.State, row.Code, row.RequestID = "requested", in.Code, in.ID
				}
			}
		}
		s.Servers = append(s.Servers, row)
	}
	return s
}
