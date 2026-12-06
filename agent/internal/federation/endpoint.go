package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Address changes between paired servers (D-028, docs/PAIRING.md).
//
// A paired server whose LAN address changed tells each enrolled peer over
// mutual TLS, and a peer also notices a signed announcement from an enrolled
// key at a new address. Either way the receiver changes its registry only
// after it has itself connected to the new address and found the pinned key
// and the registered node ID answering there. Nothing here can add a server
// or change which key a registry entry trusts.

const (
	// endpointPause is the least time between two checks of a new address
	// for one paired server.
	endpointPause   = 30 * time.Second
	maxEndpointBody = 256
)

type endpointNotice struct {
	Endpoint string `json:"endpoint"`
}

type endpointState struct {
	mu    sync.Mutex
	pause time.Duration
	tried map[string]time.Time // by fingerprint: the last check of a new address
	told  map[string]string    // by fingerprint: the own address that peer has acknowledged
}

var (
	errEndpointRate       = errors.New("asked too often; try again in a moment")
	errEndpointOutside    = errors.New("the address is not a private address on this server's own network")
	errEndpointUnverified = errors.New("the paired server did not answer at that address")
)

// endpointCandidate does the cheap checks on a new address for an enrolled
// peer and spends one attempt of its allowance. unchanged means there is
// nothing to do.
func (o *Overview) endpointCandidate(p Peer, endpoint string, now time.Time) (unchanged bool, err error) {
	if LANEndpoint(endpoint) != nil {
		return false, errEndpointOutside
	}
	if endpoint == p.Endpoint {
		return true, nil
	}
	to, _ := netip.ParseAddrPort(endpoint)
	own, err := netip.ParseAddrPort(o.Address())
	if err != nil {
		return false, errEndpointOutside
	}
	_, subnet, err := o.Net.Subnet(own.Addr())
	if err != nil || !subnet.Contains(to.Addr()) || to.Addr() == own.Addr() {
		return false, errEndpointOutside
	}
	e := &o.ep
	e.mu.Lock()
	defer e.mu.Unlock()
	pause := e.pause
	if pause == 0 {
		pause = endpointPause
	}
	if last, ok := e.tried[p.Fingerprint]; ok && now.Sub(last) < pause {
		return false, errEndpointRate
	}
	if e.tried == nil {
		e.tried = map[string]time.Time{}
	}
	e.tried[p.Fingerprint] = now
	return false, nil
}

// endpointMove connects to the new address and, only if the pinned key and
// node ID answer there, records it. It reports whether the registry changed.
func (o *Overview) endpointMove(ctx context.Context, p Peer, endpoint string) (bool, error) {
	moved := p
	moved.Endpoint = endpoint
	if _, _, err := o.reach(ctx, moved); err != nil {
		return false, errEndpointUnverified
	}
	changed, err := o.registry().MoveEndpoint(p.Fingerprint, p.NodeID, endpoint)
	if err != nil {
		return false, err
	}
	// The registry holds the new address now, also when an earlier attempt
	// already saved it, so what was known about the old address is stale.
	o.mu.Lock()
	if row, ok := o.cache[p.Fingerprint]; ok {
		row.Peer.Endpoint = endpoint
		o.cache[p.Fingerprint] = row
	}
	o.mu.Unlock()
	return changed, nil
}

// handleEndpoint serves POST /v1/peers/endpoint: an enrolled server says
// where it listens now. The caller is the pinned identity of this very
// connection; the address is still checked by connecting back to it.
func (o *Overview) handleEndpoint(w http.ResponseWriter, r *http.Request) {
	caller, _ := r.Context().Value(callerKey{}).(Peer)
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEndpointBody))
	var in endpointNotice
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || caller.Fingerprint == "" || dec.Decode(&in) != nil {
		http.Error(w, "rejected", http.StatusBadRequest)
		return
	}
	result := "unchanged"
	unchanged, err := o.endpointCandidate(caller, in.Endpoint, time.Now())
	if err == nil && !unchanged {
		var changed bool
		if changed, err = o.endpointMove(r.Context(), caller, in.Endpoint); changed {
			result = "updated"
		}
	}
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"result": result})
	case errors.Is(err, errEndpointRate):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case errors.Is(err, errEndpointOutside):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, errEndpointUnverified):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}
}

// endpointHeard is called for a valid announcement. When it comes from an
// enrolled key and node at another address than the registry holds, the new
// address is checked and recorded. It returns at once when there is nothing
// to do; run is given the slow part.
func (o *Overview) endpointHeard(f Found, now time.Time, run func(func(context.Context))) {
	peers, err := Peers(o.dir)
	if err != nil {
		return
	}
	p, ok := peers[f.Fingerprint]
	if !ok || p.NodeID != f.NodeID || p.Endpoint == f.Endpoint {
		return
	}
	if unchanged, err := o.endpointCandidate(p, f.Endpoint, now); err != nil || unchanged {
		return
	}
	run(func(ctx context.Context) { _, _ = o.endpointMove(ctx, p, f.Endpoint) })
}

// TellEndpoint tells every enrolled peer that has not acknowledged it yet
// where this server listens. It returns how many are still to be told. A
// peer on a version without the route counts as told: nothing more can be
// done for it from here.
func (o *Overview) TellEndpoint(ctx context.Context) int {
	own := o.Address()
	if LANEndpoint(own) != nil {
		return 0
	}
	peers, err := Peers(o.dir)
	if err != nil {
		return 0
	}
	e := &o.ep
	e.mu.Lock()
	if e.told == nil {
		e.told = map[string]string{}
	}
	for pin := range e.told {
		if _, ok := peers[pin]; !ok {
			delete(e.told, pin)
		}
	}
	var todo []Peer
	for pin, p := range peers {
		if e.told[pin] != own {
			todo = append(todo, p)
		}
	}
	e.mu.Unlock()
	var wg sync.WaitGroup
	results := make([]bool, len(todo))
	for i, p := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = o.tellEndpoint(ctx, p, own)
		}()
	}
	wg.Wait()
	pending := 0
	e.mu.Lock()
	for i, ok := range results {
		if ok {
			e.told[todo[i].Fingerprint] = own
		} else {
			pending++
		}
	}
	e.mu.Unlock()
	return pending
}

func (o *Overview) tellEndpoint(ctx context.Context, p Peer, own string) bool {
	client, err := o.peerClient(p)
	if err != nil {
		return false
	}
	body, _ := json.Marshal(endpointNotice{Endpoint: own})
	one, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(one, http.MethodPost, "https://"+p.Endpoint+"/v1/peers/endpoint", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed
}
