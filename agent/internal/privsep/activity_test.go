package privsep

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

// The network process may add only the entries that describe the pairing
// exchange, attributed by the main process, and only at a bounded rate.
// What the main process does itself cannot be written from outside.
func TestHelperAcceptsOnlyPairingEntries(t *testing.T) {
	f := newFixture(t)
	log := audit.New("run")
	now := time.Unix(1_800_000_000, 0)
	f.h.Audit, f.h.Now = log.Add, func() time.Time { return now }
	f.h.Activity = func(epoch string, since uint64) audit.Answer { return log.Since(epoch, since, 0) }
	peer := otherPeer(t, 6)
	send := func(kind, subject, detail string) int {
		raw, _ := json.Marshal(map[string]string{"kind": kind, "subject": subject, "detail": detail})
		code, _ := f.do("POST", "/audit", raw)
		return code
	}
	for _, kind := range []string{audit.PairingRequested, audit.PairingApproved, audit.PairingDeclined, audit.PairingCancelled} {
		if code := send(kind, peer.Fingerprint, ""); code != http.StatusOK {
			t.Fatalf("%s refused: %d", kind, code)
		}
	}
	if code := send(audit.IntroductionRefused, peer.Fingerprint, "pairing locked"); code != http.StatusOK {
		t.Fatal("refused introduction not recorded")
	}
	// In split mode the refusal of an introduced server that did not
	// confirm itself is recorded too (candidate review M-07).
	if code := send(audit.IntroductionRefused, peer.Fingerprint, "identity not confirmed"); code != http.StatusOK {
		t.Fatal("unconfirmed introduction not recorded")
	}
	for _, kind := range []string{audit.PeerAdded, audit.PeerRemoved, audit.PairingLocked, audit.PairingUnlocked, audit.ControlsEnabled,
		audit.ControlsDisabled, audit.ProfileApproved, audit.Task, audit.AddressChanged, audit.AlertRaised, "anything"} {
		if code := send(kind, peer.Fingerprint, ""); code == http.StatusOK {
			t.Errorf("the network process wrote a %q entry", kind)
		}
	}
	for name, body := range map[string][]string{
		"no subject":     {audit.PairingApproved, "", ""},
		"path subject":   {audit.PairingApproved, "/etc/passwd", ""},
		"node ID":        {audit.PairingApproved, peer.NodeID, ""},
		"free detail":    {audit.PairingApproved, peer.Fingerprint, "approved by root on purpose"},
		"markup detail":  {audit.IntroductionRefused, peer.Fingerprint, "<b>x</b>"},
		"long subject":   {audit.PairingApproved, strings.Repeat("a", 65), ""},
		"upper subject":  {audit.PairingApproved, strings.ToUpper(peer.Fingerprint), ""},
		"space subject":  {audit.PairingApproved, " " + peer.Fingerprint[1:], ""},
		"detail on kind": {audit.PairingRequested, peer.Fingerprint, "something else"},
		"identity text":  {audit.PairingApproved, peer.Fingerprint, "identity not confirmed"},
		"direct text":    {audit.PairingApproved, peer.Fingerprint, "direct pairing required"},
	} {
		if code := send(body[0], body[1], body[2]); code == http.StatusOK {
			t.Errorf("accepted: %s", name)
		}
	}
	if code, _ := f.do("POST", "/audit", []byte(`{"kind":"pairing-approved","subject":"`+peer.Fingerprint+`","actor":"server"}`)); code == http.StatusOK {
		t.Error("the network process chose its own actor")
	}
	got := log.Since("", 0, 0).Entries
	if len(got) != 6 || got[1].Actor != audit.Administrator || got[4].Actor != audit.Peer || got[4].Detail != "pairing locked" || got[5].Detail != "identity not confirmed" {
		t.Fatalf("recorded: %+v", got)
	}
	// A burst is cut off; time brings entries back slowly.
	accepted := 0
	for i := 0; i < 200; i++ {
		if send(audit.PairingRequested, peer.Fingerprint, "") == http.StatusOK {
			accepted++
		}
	}
	if accepted > 40 {
		t.Fatalf("%d entries accepted in one instant", accepted)
	}
	now = now.Add(10 * time.Second)
	accepted = 0
	for i := 0; i < 50; i++ {
		if send(audit.PairingRequested, peer.Fingerprint, "") == http.StatusOK {
			accepted++
		}
	}
	if accepted != 5 {
		t.Fatalf("%d entries accepted after ten seconds, want 5", accepted)
	}

	// Adding a server writes the main process's own entry.
	before := len(log.Since("", 0, 0).Entries)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal("peer refused")
	}
	entries := log.Since("", 0, 0).Entries
	if len(entries) != before+1 || entries[before].Kind != audit.PeerAdded || entries[before].Actor != audit.Server || entries[before].Subject != peer.Fingerprint || entries[before].Detail != "paired" {
		t.Fatalf("peer-added entry: %+v", entries[before:])
	}

	// Reading: bounded arguments, the record's own answer.
	code, raw := f.do("GET", "/activity?since=0&epoch=", nil)
	var answer audit.Answer
	if code != http.StatusOK || json.Unmarshal(raw, &answer) != nil || len(answer.Entries) != before+1 {
		t.Fatalf("activity: %d %s", code, raw)
	}
	for _, query := range []string{"", "?since=x", "?since=-1", "?since=1&epoch=" + strings.Repeat("e", 65)} {
		if code, _ := f.do("GET", "/activity"+query, nil); code == http.StatusOK {
			t.Errorf("/activity%s accepted", query)
		}
	}
}
