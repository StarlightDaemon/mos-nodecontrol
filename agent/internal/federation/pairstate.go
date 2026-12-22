package federation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
)

// Avoid exporting storage paths, private values or helper errors to a
// browser, notification, remote peer or activity log.
var ErrPairingStorage = errors.New("Pairing state could not be confirmed. Check storage and the links on both servers before unlocking pairing again.")

const maxPairingState = 1 << 20

func EmptyPairingState() []byte {
	return []byte(`{"version":1,"inbound":[],"outbound":[]}`)
}

// ReadPairingFile is also used by the supervisor when seeding a new
// worker. Never follow a replacement or send a different file to it.
func ReadPairingFile(dir string) ([]byte, error) {
	raw, err := readPrivateFile(dir, PairingFile, maxPairingState)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil || !ValidPairingState(raw) {
		return nil, ErrPairingStorage
	}
	return raw, nil
}

func endpointHost(endpoint string) string {
	addr, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return ""
	}
	return addr.Addr().String()
}

func ValidPairingState(raw []byte) bool {
	if !jsoncheck.UniqueKeys(raw) {
		return false
	}
	var f pairFile
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.Decode(new(any)) != io.EOF || f.Version != 1 || f.Inbound == nil || f.Outbound == nil ||
		len(f.Inbound) > maxInbound+maxPeers || len(f.Outbound) > maxOutbound {
		return false
	}
	ids := map[string]bool{}
	valid := func(id string, digits int) bool {
		if !id4(id) || ids[id] || (digits != 0 && digits != shortCode && digits != longCode) {
			return false
		}
		ids[id] = true
		return true
	}
	for _, r := range f.Inbound {
		if r == nil || !valid(r.ID, r.Digits) || !ValidPeer(r.From) || r.From.IntroducedBy != "" || !cleanHostname(r.Hostname) ||
			(r.State != "pending" && r.State != "approved") || r.Expires <= 0 || r.Created <= 0 || r.Expires > r.Created+int64(pairLifetime.Seconds()) {
			return false
		}
		if r.State == "approved" && len(r.NonceA)+len(r.NonceB)+len(r.Commitment) == 0 {
			continue
		}
		if len(r.NonceA) != 32 || len(r.NonceB) != 32 || !bytes.Equal(commitment(r.NonceA), r.Commitment) {
			return false
		}
	}
	for _, r := range f.Outbound {
		if r == nil || !valid(r.ID, r.Digits) || !pinPattern.MatchString(r.Fingerprint) || LANEndpoint(r.Endpoint) != nil ||
			(!cleanHostname(r.Hostname) && r.Hostname != endpointHost(r.Endpoint)) || r.Expires <= 0 || len(r.NonceA) != 32 || len(r.NonceB) != 32 {
			return false
		}
	}
	return true
}

// The in-process agent has no supervisor to persist the request. Sync the
// containing directory as well as the file before acknowledging a change.
func writePairingState(dir string, content []byte) error {
	tmp, err := os.CreateTemp(dir, ".pairing-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(content); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), filepath.Join(dir, PairingFile)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (p *Pairing) storageFailure() error {
	p.failed.Store(true)
	p.in, p.out = nil, nil
	p.completedWindow, p.completedPeer = 0, ""
	// In split mode the helper independently closes the authoritative
	// permission. Also close this process's view if storage permits.
	_ = SetPairingLock(p.o.dir, true)
	p.Log("could not confirm pairing state")
	p.event("failed", "%s", ErrPairingStorage.Error())
	return ErrPairingStorage
}
