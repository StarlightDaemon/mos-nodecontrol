package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// Link hints and removal suggestions (OL-027, D-066). Both only inform an
// administrator: a hint fills in the normal pairing, with its compared code;
// a suggestion offers the normal Remove link. Neither adds, removes or
// changes a link by itself, on any server.

const (
	// SuggestionsFile holds the removal suggestions this server received,
	// at most maxSuggestions, in the state folder (root only).
	SuggestionsFile = "link-suggestions.json"
	maxSuggestions  = 32
	maxLinks        = 64
)

var pinPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// LinkEntry is one server a linked server is linked to.
type LinkEntry struct {
	NodeID      string `json:"node_id"`
	Hostname    string `json:"hostname,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Endpoint    string `json:"endpoint"`
}

type linksAnswer struct {
	Links []LinkEntry `json:"links"`
	// MAC is the answering server's own cluster interface address, for
	// Wake-on-LAN (D-071); only ever sent in this signed answer.
	MAC string `json:"mac,omitempty"`
}

// Hint is a server linked to one or more of this server's linked servers
// and not to this one.
type Hint struct {
	LinkEntry
	// Via lists the node IDs of the linked servers that know it.
	Via []string `json:"via"`
}

// Hints is the answer to the link-hints action.
type Hints struct {
	Hints []Hint `json:"hints"`
	// Unanswered lists linked servers that gave no list (offline, older).
	Unanswered []string `json:"unanswered"`
}

// Suggestion is one removal notice waiting for an administrator.
type Suggestion struct {
	ID string `json:"id"`
	// From is the server that removed its link; FromPin its key fingerprint.
	From    string `json:"from"`
	FromPin string `json:"from_fingerprint"`
	// NodeID and Fingerprint name the server it removed, linked here too.
	NodeID      string `json:"node_id"`
	Fingerprint string `json:"fingerprint"`
	Time        int64  `json:"time"`
}

type removalNotice struct {
	NodeID      string `json:"node_id"`
	Fingerprint string `json:"fingerprint"`
}

// answerLinks answers a linked server's signed links request: this
// server's other links, never the asker's own entry.
func (s *Service) answerLinks(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		write(w, nil, err)
		return
	}
	out := linksAnswer{Links: []LinkEntry{}, MAC: s.ownMAC()}
	for _, p := range peers {
		if p.NodeID == actor || len(out.Links) >= maxLinks {
			continue
		}
		out.Links = append(out.Links, LinkEntry{NodeID: p.NodeID, Hostname: s.Federation.KnownHostname(p), Fingerprint: p.Fingerprint, Endpoint: p.Endpoint})
	}
	sort.Slice(out.Links, func(i, j int) bool { return out.Links[i].NodeID < out.Links[j].NodeID })
	write(w, out, nil)
}

// usable checks an entry received from a linked server.
func usable(e LinkEntry) bool {
	ap, err := netip.ParseAddrPort(e.Endpoint)
	return id(e.NodeID) && pinPattern.MatchString(e.Fingerprint) && err == nil && ap.Addr().IsPrivate() && ap.Port() != 0
}

// LinkHints asks every linked server for its links and returns the servers
// none of this server's links point to. A server whose key or node ID is
// already known here (linked, or on record as a signer under another key)
// is left out.
func (s *Service) LinkHints(parent context.Context) (Hints, error) {
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return Hints{}, err
	}
	mine := map[string]bool{s.NodeID(): true}
	for pin, p := range peers {
		mine[pin], mine[p.NodeID] = true, true
	}
	list := make([]federation.Peer, 0, len(peers))
	for _, p := range peers {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].NodeID < list[j].NodeID })
	answers := make([]*linksAnswer, len(list))
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var a linksAnswer
			if s.rpc(ctx, p.NodeID, "links", struct{}{}, &a) == nil {
				answers[i] = &a
			}
		}()
	}
	wg.Wait()
	out := Hints{Hints: []Hint{}, Unanswered: []string{}}
	found := map[string]int{}
	macs := map[string]string{}
	for i, a := range answers {
		if a != nil && a.MAC != "" {
			macs[list[i].NodeID] = strings.ToLower(a.MAC)
		}
	}
	s.rememberMACs(macs)
	for i, a := range answers {
		if a == nil {
			out.Unanswered = append(out.Unanswered, list[i].NodeID)
			continue
		}
		for n, e := range a.Links {
			if n >= maxLinks {
				break
			}
			if !usable(e) || mine[e.Fingerprint] || mine[e.NodeID] {
				continue
			}
			if known, err := s.signerOf(e.NodeID); err != nil || (known != "" && known != e.Fingerprint) {
				continue // on record here under another key (D-041)
			}
			if !federation.CleanHostname(e.Hostname) {
				e.Hostname = ""
			}
			if at, ok := found[e.Fingerprint]; ok {
				if out.Hints[at].NodeID == e.NodeID {
					out.Hints[at].Via = append(out.Hints[at].Via, list[i].NodeID)
				}
				continue
			}
			found[e.Fingerprint] = len(out.Hints)
			out.Hints = append(out.Hints, Hint{LinkEntry: e, Via: []string{list[i].NodeID}})
		}
	}
	return out, nil
}

// Notify only the other links the administrator reviewed. A new partner
// must not learn about removals from an earlier configuration.
func (s *Service) tellRemoval(parent context.Context, removed federation.LinkAccess, others []federation.LinkAccess) (int, []string) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	sent := make([]bool, len(others))
	var wg sync.WaitGroup
	for i, p := range others {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if current, err := federation.AccessFor(s.Config.StateDir, p.NodeID); err != nil || current != p {
				return
			}
			var ok bool
			sent[i] = s.rpc(ctx, p.NodeID, "removal-notice", removalNotice{NodeID: removed.NodeID, Fingerprint: removed.Fingerprint}, &ok) == nil && ok
		}()
	}
	wg.Wait()
	pending := []string{}
	for i, ok := range sent {
		if !ok {
			pending = append(pending, others[i].NodeID)
		}
	}
	return len(sent) - len(pending), pending
}

// receiveRemoval stores a linked server's notice that it removed its link
// to a server that is linked here too. It removes nothing.
func (s *Service) receiveRemoval(actor string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var n removalNotice
	if err := decode(http.MaxBytesReader(w, r.Body, 4096), &n); err != nil {
		write(w, nil, err)
		return
	}
	if !id(n.NodeID) || !pinPattern.MatchString(n.Fingerprint) || n.NodeID == actor {
		write(w, nil, errors.New("invalid removal notice"))
		return
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		write(w, nil, err)
		return
	}
	about, linked := peers[n.Fingerprint]
	fromPin := ""
	for pin, p := range peers {
		if p.NodeID == actor {
			fromPin = pin
		}
	}
	if !linked || about.NodeID != n.NodeID || fromPin == "" {
		write(w, false, nil) // not linked here: nothing to suggest
		return
	}
	suggestionsMu.Lock()
	defer suggestionsMu.Unlock()
	list, _ := s.readSuggestions()
	for _, old := range list {
		if old.From == actor && old.Fingerprint == n.Fingerprint {
			write(w, true, nil) // already waiting
			return
		}
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	list = append(list, Suggestion{ID: hex.EncodeToString(b[:]), From: actor, FromPin: fromPin, NodeID: n.NodeID, Fingerprint: n.Fingerprint, Time: time.Now().Unix()})
	if len(list) > maxSuggestions {
		list = list[len(list)-maxSuggestions:]
	}
	if err := s.writeSuggestions(list); err != nil {
		write(w, nil, err)
		return
	}
	s.audit(audit.RemovalSuggested, audit.Peer, n.Fingerprint, fromPin)
	write(w, true, nil)
}

var suggestionsMu sync.Mutex

func (s *Service) readSuggestions() ([]Suggestion, error) {
	f, err := os.OpenFile(filepath.Join(s.Config.StateDir, SuggestionsFile), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return []Suggestion{}, nil
	}
	if err != nil {
		return []Suggestion{}, err
	}
	defer f.Close()
	var list []Suggestion
	if err := json.NewDecoder(http.MaxBytesReader(nil, f, 64<<10)).Decode(&list); err != nil {
		return []Suggestion{}, err
	}
	out := []Suggestion{}
	for _, x := range list {
		if len(x.ID) == 16 && id(x.From) && id(x.NodeID) && pinPattern.MatchString(x.Fingerprint) && pinPattern.MatchString(x.FromPin) {
			out = append(out, x)
		}
	}
	return out, nil
}

func (s *Service) writeSuggestions(list []Suggestion) error {
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Config.StateDir, ".link-suggestions-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.Config.StateDir, SuggestionsFile))
}

// Suggestions lists the waiting suggestions about servers still linked here.
func (s *Service) Suggestions() ([]Suggestion, error) {
	suggestionsMu.Lock()
	defer suggestionsMu.Unlock()
	list, err := s.readSuggestions()
	if err != nil {
		return list, err
	}
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return []Suggestion{}, err
	}
	out := []Suggestion{}
	for _, x := range list {
		if p, ok := peers[x.Fingerprint]; ok && p.NodeID == x.NodeID {
			out = append(out, x)
		}
	}
	return out, nil
}

// ServeSuggestions answers the local socket: GET /suggestions.
func (s *Service) ServeSuggestions(w http.ResponseWriter, _ *http.Request) {
	list, err := s.Suggestions()
	write(w, map[string]any{"suggestions": list}, err)
}

// dropSuggestions forgets the suggestions about one server (after it was
// removed here) or one suggestion by its ID; it returns what it dropped.
func (s *Service) dropSuggestions(pin, sid string) []Suggestion {
	suggestionsMu.Lock()
	defer suggestionsMu.Unlock()
	list, err := s.readSuggestions()
	if err != nil {
		return nil
	}
	kept, dropped := []Suggestion{}, []Suggestion{}
	for _, x := range list {
		if (pin != "" && x.Fingerprint == pin) || (sid != "" && x.ID == sid) {
			dropped = append(dropped, x)
		} else {
			kept = append(kept, x)
		}
	}
	if len(dropped) > 0 {
		_ = s.writeSuggestions(kept)
	}
	return dropped
}
