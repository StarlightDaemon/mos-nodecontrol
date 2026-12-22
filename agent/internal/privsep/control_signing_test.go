package privsep

import (
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

// Control messages between servers are signed by the root processes
// (package control, D-041). The helper's list stays closed: the network
// process gets no such signature from it, cannot see the root process's
// record of signers, and cannot write the refusal entry itself.

func controlTexts(self, other string) map[string][]byte {
	hash := strings.Repeat("ab", 32)
	return map[string][]byte{
		"request": []byte(strings.Join([]string{"mos-nodecontrol control request v1", self, other, "POST", "commit", "AAAAAAAAAAAAAAAAAAAAAA", hash}, "\n")),
		"answer":  []byte(strings.Join([]string{"mos-nodecontrol control answer v1", self, other, "POST", "commit", "AAAAAAAAAAAAAAAAAAAAAA", hash, "200", hash}, "\n")),
	}
}

func TestHelperNeverSignsAControlMessage(t *testing.T) {
	f := newFixture(t)
	other := otherPeer(t, 9)
	for name, text := range controlTexts(f.id.NodeID, other.NodeID) {
		padded := append([]byte(strings.Repeat(" ", 64)), text...)
		wrapped := []byte(`{"proto":"mos-nodecontrol/pair/1","type":"` + strings.ReplaceAll(string(text), "\n", `\n`) + `"}`)
		for route, inputs := range map[string][][]byte{
			"/sign/handshake": {text, padded},
			"/sign/message":   {text, padded},
		} {
			for _, input := range inputs {
				if code, sig := f.do("POST", route, input); code == http.StatusOK {
					t.Errorf("%s signed a control %s text: %x", route, name, sig)
				}
			}
		}
		// A pairing message may hold any text in a field; what is then signed
		// is the JSON object, which a root process never takes for a control
		// message: that text starts with the fixed label, not with "{".
		if code, _ := f.do("POST", "/sign/message", wrapped); code == http.StatusOK && wrapped[0] != '{' {
			t.Fatal("the test's wrapped message is not a JSON object")
		}
	}
	if code, _ := f.do("POST", "/sign/control", []byte("{}")); code == http.StatusOK {
		t.Fatal("the helper has a route that signs control messages")
	}
}

func TestSignerRecordIsNotGivenToTheNetworkProcess(t *testing.T) {
	f := newFixture(t)
	record := `{"version":1,"signers":{}}`
	if err := os.WriteFile(filepath.Join(f.h.StateDir, "control-signers.json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.h.SyncMirror(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(f.h.MirrorDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "signers") {
			t.Fatalf("the network process's folder holds %s", e.Name())
		}
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/state/control-signers.json"}, {"PUT", "/state/control-signers.json"}, {"DELETE", "/state/control-signers.json"},
		{"GET", "/signers"}, {"POST", "/signers"}, {"POST", "/registry/signers"},
	} {
		if code, body := f.do(c.method, c.path, []byte("{}")); code == http.StatusOK {
			t.Errorf("%s %s answered 200: %s", c.method, c.path, body)
		}
	}
	after, err := os.ReadFile(filepath.Join(f.h.StateDir, "control-signers.json"))
	if err != nil || string(after) != record {
		t.Fatalf("the record changed: %s %v", after, err)
	}
}

func TestNetworkProcessCannotReportAControlRefusal(t *testing.T) {
	f := newFixture(t)
	var entries []string
	f.h.Audit = func(kind, actor, subject, detail string) { entries = append(entries, kind) }
	body := []byte(`{"kind":"` + audit.ControlRefused + `","subject":"` + strings.Repeat("ab", 32) + `","detail":""}`)
	if code, _ := f.do("POST", "/audit", body); code == http.StatusOK || len(entries) != 0 {
		t.Fatalf("the network process wrote a control-refused entry: %d %v", code, entries)
	}
}

// The helper hands the signature on untouched and still names the caller
// itself; it does not judge the signature (the control code does).
func TestHelperPassesTheSignatureOn(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 9)
	if code, body := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got []string
	f.h.Control = func(actor string, w http.ResponseWriter, r *http.Request) {
		got = append(got, actor, r.Header.Get("Nodecontrol-Signature"), r.Header.Get(CallerHeader))
		w.Header().Set("Nodecontrol-Answer-Signature", "v1;answer")
		w.WriteHeader(http.StatusOK)
	}
	if code, _ := f.do("POST", "/control/command", []byte("{}"), CallerHeader, peer.NodeID, "Nodecontrol-Signature", "v1;abc"); code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if len(got) != 3 || got[0] != peer.NodeID || got[1] != "v1;abc" || got[2] != "" {
		t.Fatalf("%q", got)
	}
}

// The record that ties a node ID to its first key (D-041) is the main
// process's own: not copied for the network process, no helper route.
func TestNodeKeyRecordIsNotGivenToTheNetworkProcess(t *testing.T) {
	f := newFixture(t)
	record := `{"version":1,"nodes":{}}`
	path := filepath.Join(f.h.StateDir, federation.NodeKeysFile)
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.h.SyncMirror(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.h.MirrorDir, federation.NodeKeysFile)); !os.IsNotExist(err) {
		t.Fatalf("the network process's folder holds the record: %v", err)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/state/" + federation.NodeKeysFile}, {"PUT", "/state/" + federation.NodeKeysFile}, {"DELETE", "/state/" + federation.NodeKeysFile},
		{"GET", "/node-keys"}, {"POST", "/node-keys"}, {"POST", "/registry/node-keys"},
	} {
		if code, body := f.do(c.method, c.path, []byte("{}")); code == http.StatusOK {
			t.Errorf("%s %s answered 200: %s", c.method, c.path, body)
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != record {
		t.Fatalf("the record changed: %s %v", after, err)
	}
}
