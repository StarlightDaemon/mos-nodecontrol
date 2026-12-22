package federation

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
)

// Permissions are inbound, local decisions. Pairing alone permits the
// identity and health summary. None of these switches enables the local
// workload controls or the separate host-wide permissions.
type Permissions struct {
	Inventory   bool `json:"inventory"`
	Workloads   bool `json:"workloads"`
	Maintenance bool `json:"maintenance"`
	Deploy      bool `json:"deploy"`
	Terminal    bool `json:"terminal"`
}

func (p Permissions) valid() bool {
	return p.Inventory || p == (Permissions{})
}

// LinkAccess is stored separately from Peer. A wire invitation, address
// refresh or introduction cannot carry permissions. Review changes on
// every decision, even if the same key is paired twice in a second.
type LinkAccess struct {
	NodeID      string      `json:"node_id"`
	Fingerprint string      `json:"fingerprint"`
	Review      string      `json:"review"`
	Allow       Permissions `json:"allow"`
}

func newAccess(peer Peer, allow Permissions) LinkAccess {
	var b [32]byte
	rand.Read(b[:])
	return LinkAccess{peer.NodeID, peer.Fingerprint, hex.EncodeToString(b[:]), allow}
}

func (a LinkAccess) valid(p Peer) bool {
	return a.NodeID == p.NodeID && a.Fingerprint == p.Fingerprint && pinPattern.MatchString(a.Review) && a.Allow.valid()
}

// AccessFor reads the authoritative registry on every check. A legacy
// entry is a valid link with no extra rights until a local review.
func AccessFor(dir, node string) (LinkAccess, error) {
	r, err := read(dir)
	if err != nil {
		return LinkAccess{}, errors.New("cannot check local peer permissions")
	}
	for pin, p := range r.Peers {
		if p.NodeID == node {
			if a, ok := r.Access[pin]; ok {
				return a, nil
			}
			return LinkAccess{NodeID: node, Fingerprint: pin}, nil
		}
	}
	return LinkAccess{}, ErrNotEnrolled
}

// ReviewAccess is for the local administrator only. Assign review IDs to
// old links under the same lock as enrollment and retirement.
func ReviewAccess(dir string) ([]LinkAccess, error) {
	r, err := read(dir)
	if err != nil {
		return nil, err
	}
	if r.Version < registryVersion {
		if err = edit(dir, func(registry) error { return nil }); err != nil {
			return nil, err
		}
		if r, err = read(dir); err != nil {
			return nil, err
		}
	}
	out := make([]LinkAccess, 0, len(r.Access))
	for _, a := range r.Access {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out, nil
}

// SetAccess and SuspendRemote deliberately have no Registry interface
// methods. The unprivileged network process cannot invoke them.
func SetAccess(dir string, next LinkAccess) error {
	return edit(dir, func(r registry) error {
		p, ok := r.Peers[next.Fingerprint]
		if !ok || !next.valid(p) || r.Access[next.Fingerprint].Review != next.Review {
			return errors.New("link or permissions changed, review the linked server again")
		}
		r.Access[next.Fingerprint] = newAccess(p, next.Allow)
		return nil
	})
}

// RevokeReviewed compares the actual link under the registry lock. A grant
// change or fresh enrollment, even of the same key, invalidates the review.
func RevokeReviewed(dir string, seen LinkAccess) error {
	return edit(dir, func(r registry) error {
		p, ok := r.Peers[seen.Fingerprint]
		if !ok || !seen.valid(p) || r.Access[seen.Fingerprint] != seen {
			return errors.New("the link changed, review it again before removing it")
		}
		delete(r.Peers, seen.Fingerprint)
		return nil
	})
}

// Emergency removal and suspension must still work with damaged key
// history. Skip its update only when every remaining identity is unchanged
// and the edit merely removes links or reduces their permissions.
func restrictsLinks(before map[string]Peer, previous map[string]LinkAccess, next registry) bool {
	reduced := len(next.Peers) < len(before)
	for pin, peer := range next.Peers {
		if old, ok := before[pin]; !ok || old != peer {
			return false
		}
		grant := next.Access[pin]
		if grant == previous[pin] {
			continue
		}
		old, want := previous[pin].Allow, grant.Allow
		if !grant.valid(peer) || (want.Inventory && !old.Inventory) || (want.Workloads && !old.Workloads) ||
			(want.Maintenance && !old.Maintenance) || (want.Terminal && !old.Terminal) || (want.Deploy && !old.Deploy) {
			return false
		}
		reduced = true
	}
	return reduced
}

// SuspendRemote clears every per-link control without touching inventory
// grants. Rotate all reviews to invalidate any open approval dialog.
func SuspendRemote(dir string) error {
	return edit(dir, func(r registry) error {
		for pin, p := range r.Peers {
			r.Access[pin] = newAccess(p, Permissions{Inventory: r.Access[pin].Allow.Inventory})
		}
		return nil
	})
}
