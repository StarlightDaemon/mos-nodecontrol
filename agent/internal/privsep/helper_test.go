package privsep

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

type fixture struct {
	t       *testing.T
	h       *Helper
	id      *identity.Identity
	handler http.Handler
	calls   []string
	notes   []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := testutil.TempDir(t)
	state, mirror := filepath.Join(dir, "state"), filepath.Join(dir, "net")
	id, _, err := identity.LoadOrCreate(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := federation.SetPairingLock(state, false); err != nil {
		t.Fatal(err)
	}
	if err := PrepareMirror(mirror, nil); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, id: id}
	f.h = &Helper{StateDir: state, MirrorDir: mirror, AcceptIntroductions: true,
		Facts: func() Facts { return Facts{Hostname: "alpha", NodeID: id.NodeID, Status: "ok"} },
		Node:  func(context.Context) (federation.Node, bool) { return federation.Node{NodeID: id.NodeID}, true },
		Metrics: func(res string, since uint64, epoch string, static, series bool) federation.NodeMetrics {
			return federation.NodeMetrics{NodeID: id.NodeID}
		},
		Control: func(actor string, w http.ResponseWriter, r *http.Request) {
			f.calls = append(f.calls, actor+" "+r.URL.Path+" "+r.Header.Get(CallerHeader))
			w.WriteHeader(http.StatusOK)
		},
		Notify: func(title, message string) { f.notes = append(f.notes, title+"|"+message) },
	}
	if err := f.h.Seed(); err != nil {
		t.Fatal(err)
	}
	f.handler = f.h.Handler()
	return f
}

func (f *fixture) do(method, path string, body []byte, header ...string) (int, []byte) {
	f.t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

func otherPeer(t *testing.T, last byte) federation.Peer {
	t.Helper()
	id, _, err := identity.LoadOrCreate(filepath.Join(testutil.TempDir(t), "other"))
	if err != nil {
		t.Fatal(err)
	}
	return federation.Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: fmt.Sprintf("10.0.0.%d:9443", last), Added: time.Now().Unix()}
}

func (f *fixture) add(p federation.Peer) []byte {
	req := addRequest{Peer: p, Introduced: p.IntroducedBy != ""}
	if !req.Introduced {
		req.Window = federation.PairingWindowID(f.h.MirrorDir)
	}
	raw, _ := json.Marshal(req)
	return raw
}

func TestDirectEnrollmentRequiresOriginalWindow(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 6)
	old := f.add(peer)
	for _, lock := range []bool{true, false} {
		if err := f.h.SetLock(lock); err != nil {
			t.Fatal(err)
		}
	}
	fresh := f.add(peer)
	if bytes.Equal(old, fresh) {
		t.Fatal("test did not rotate the window")
	}
	missing, _ := json.Marshal(addRequest{Peer: peer})
	for _, data := range [][]byte{old, missing} {
		if code, reason := f.do("POST", "/registry/add", data); code != http.StatusConflict || string(reason) != "locked" {
			t.Fatalf("unexpected refusal %d %s", code, reason)
		}
		for _, dir := range []string{f.h.StateDir, f.h.MirrorDir} {
			if peers, err := federation.Peers(dir); err != nil || len(peers) != 0 {
				t.Fatal("stale request changed the registry", err)
			}
		}
	}
	if code, _ := f.do("POST", "/registry/add", fresh); code != http.StatusOK {
		t.Fatal("fresh direct request refused", code)
	}
}

// Everything outside the closed list is refused: unknown routes, wrong
// methods, and anything that looks like a file name or a path.
func TestHelperHasNoOtherRoutes(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/state/pairing"}, {"GET", "/state/node.key"}, {"PUT", "/state/node.key"},
		{"PUT", "/state/peers.json"}, {"PUT", "/state/pairing.lock"}, {"DELETE", "/state/pairing.lock"},
		{"POST", "/state/address"}, {"GET", "/sign/message"}, {"GET", "/sign/handshake"}, {"POST", "/sign/invite"},
		{"POST", "/registry/remove"}, {"POST", "/registry/unlock"}, {"POST", "/pairing/unlock"}, {"POST", "/exec"},
		{"GET", "/node.key"}, {"GET", "/state/../node.key"}, {"POST", "/identity"}, {"POST", "/profiles"}, {"POST", "/write/unlock"},
	} {
		if code, body := f.do(c.method, c.path, []byte("{}")); code == http.StatusOK {
			t.Errorf("%s %s answered 200: %s", c.method, c.path, body)
		}
	}
	// The key never appears in an answer or in the working folder.
	key, err := os.ReadFile(filepath.Join(f.h.StateDir, identity.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/identity", "/facts", "/node"} {
		if _, body := f.do("GET", path, nil); bytes.Contains(body, key[30:60]) {
			t.Errorf("%s leaks key material", path)
		}
	}
	entries, _ := os.ReadDir(f.h.MirrorDir)
	for _, e := range entries {
		if e.Name() == identity.KeyFile {
			t.Fatal("the private key was copied to the working folder")
		}
	}
}

// The helper signs three shapes and nothing else: TLS 1.3 handshake input,
// discovery messages and pairing messages.
func TestHelperSignsOnlyTheAllowedShapes(t *testing.T) {
	f := newFixture(t)
	hash := sha256.Sum256([]byte("transcript"))
	handshake := func(context string, tail []byte) []byte {
		return append(append(append(bytes.Repeat([]byte{' '}, 64), context...), 0), tail...)
	}
	good := handshake("TLS 1.3, server CertificateVerify", hash[:])
	code, sig := f.do("POST", "/sign/handshake", good)
	if code != http.StatusOK || !ed25519.Verify(f.id.PublicKey, good, sig) {
		t.Fatalf("handshake input not signed: %d", code)
	}
	if code, _ := f.do("POST", "/sign/handshake", handshake("TLS 1.3, client CertificateVerify", bytes.Repeat([]byte{7}, 48))); code != http.StatusOK {
		t.Fatal("client handshake input refused")
	}
	invite := []byte(`{"proto":"mos-nodecontrol/enroll/1","type":"invite"}`)
	for name, input := range map[string][]byte{
		"empty":             nil,
		"free text":         []byte("pay to the order of"),
		"invitation":        invite,
		"wrong context":     handshake("TLS 1.2, server CertificateVerify", hash[:]),
		"wrong hash length": handshake("TLS 1.3, server CertificateVerify", hash[:20]),
		"no zero byte":      append(append(bytes.Repeat([]byte{' '}, 64), "TLS 1.3, server CertificateVerify"...), hash[:]...),
		"short padding":     append(append(append(bytes.Repeat([]byte{' '}, 63), "TLS 1.3, server CertificateVerify"...), 0), hash[:]...),
		"invite after pad":  append(bytes.Repeat([]byte{' '}, 64), invite...),
		"too long":          handshake("TLS 1.3, server CertificateVerify", bytes.Repeat([]byte{1}, 200)),
	} {
		if code, body := f.do("POST", "/sign/handshake", input); code == http.StatusOK {
			t.Errorf("handshake signer signed %s: %x", name, body)
		}
	}
	for _, proto := range []string{"mos-nodecontrol/discover/1", "mos-nodecontrol/pair/1"} {
		message := []byte(`{"proto":"` + proto + `","type":"x"}`)
		code, sig := f.do("POST", "/sign/message", message)
		if code != http.StatusOK || !ed25519.Verify(f.id.PublicKey, message, sig) {
			t.Fatalf("%s message not signed: %d", proto, code)
		}
	}
	for name, input := range map[string][]byte{
		"invitation": invite,
		"no proto":   []byte(`{"type":"request"}`),
		"not JSON":   []byte("mos-nodecontrol/pair/1"),
		"handshake":  good,
		"oversized":  []byte(`{"proto":"mos-nodecontrol/pair/1","pad":"` + strings.Repeat("a", federation.MaxSignedMessage) + `"}`),
	} {
		if code, _ := f.do("POST", "/sign/message", input); code == http.StatusOK {
			t.Errorf("message signer signed %s", name)
		}
	}
	// The certificate is the main process's: fixed subject, a day at most.
	if code, _ := f.do("POST", "/sign/certificate", []byte(`{"not_after":"2099"}`)); code == http.StatusOK {
		t.Fatal("certificate request with arguments accepted")
	}
	code, der := f.do("POST", "/sign/certificate", nil)
	cert, err := x509.ParseCertificate(der)
	if code != http.StatusOK || err != nil {
		t.Fatal(code, err)
	}
	if cert.Subject.CommonName != f.id.NodeID || cert.NotAfter.Sub(cert.NotBefore) > federation.CertificateLifetime+2*time.Minute || cert.IsCA {
		t.Fatalf("certificate: %v, %v to %v", cert.Subject, cert.NotBefore, cert.NotAfter)
	}
}

// The registry is changed only with valid entries, never while pairing is
// locked, and introductions only from an enrolled introducer when allowed.
func TestHelperGuardsTheRegistry(t *testing.T) {
	f := newFixture(t)
	first := otherPeer(t, 6)
	if code, body := f.do("POST", "/registry/add", f.add(first)); code != http.StatusOK {
		t.Fatalf("valid peer refused: %d %s", code, body)
	}
	mirrored, err := federation.Peers(f.h.MirrorDir)
	if err != nil || len(mirrored) != 1 {
		t.Fatalf("the copy was not refreshed: %v %v", mirrored, err)
	}
	if code, body := f.do("POST", "/registry/add", f.add(first)); code != http.StatusConflict || string(body) != "enrolled" {
		t.Fatalf("second enrollment: %d %s", code, body)
	}
	second := otherPeer(t, 7)
	bad := func(change func(*federation.Peer)) []byte { p := second; change(&p); return f.add(p) }
	self := second
	self.NodeID, self.Fingerprint = f.id.NodeID, f.id.Fingerprint
	unknownField, _ := json.Marshal(map[string]any{"peer": second, "introduced": false, "window": federation.PairingWindowID(f.h.MirrorDir), "path": "/etc/passwd"})
	for name, body := range map[string][]byte{
		"public endpoint": bad(func(p *federation.Peer) { p.Endpoint = "8.8.8.8:9443" }),
		"host name":       bad(func(p *federation.Peer) { p.Endpoint = "example.org:9443" }),
		"bad node ID":     bad(func(p *federation.Peer) { p.NodeID = "../../etc" }),
		"bad fingerprint": bad(func(p *federation.Peer) { p.Fingerprint = "abc" }),
		"this server":     f.add(self),
		"unknown field":   unknownField,
		"two values":      append(f.add(second), f.add(second)...),
		"not JSON":        []byte("peer"),
		"oversized":       bytes.Repeat([]byte("a"), maxSmallBody+1),
		"mismatched flag": []byte(strings.Replace(string(f.add(second)), `"introduced":false`, `"introduced":true`, 1)),
	} {
		if code, _ := f.do("POST", "/registry/add", body); code == http.StatusOK {
			t.Errorf("registry accepted: %s", name)
		}
	}
	// An introduction needs an enrolled introducer and the setting.
	stranger := second
	stranger.IntroducedBy = otherPeer(t, 8).Fingerprint
	if code, _ := f.do("POST", "/registry/add", f.add(stranger)); code == http.StatusOK {
		t.Fatal("introduction by a server that is not enrolled accepted")
	}
	introduced := second
	introduced.IntroducedBy = first.Fingerprint
	f.h.AcceptIntroductions = false
	if code, _ := f.do("POST", "/registry/add", f.add(introduced)); code == http.StatusOK {
		t.Fatal("introduction accepted although the setting is off")
	}
	f.h.AcceptIntroductions = true
	// Locked: nothing is added, whatever the network process says.
	if err := f.h.SetLock(true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []federation.Peer{second, introduced} {
		if code, body := f.do("POST", "/registry/add", f.add(p)); code != http.StatusConflict || string(body) != "locked" {
			t.Fatalf("added while locked: %d %s", code, body)
		}
	}
	if peers, _ := federation.Peers(f.h.StateDir); len(peers) != 1 {
		t.Fatalf("registry changed while locked: %v", peers)
	}
	if !federation.PairingLocked(f.h.MirrorDir) {
		t.Fatal("the lock was not copied to the working folder")
	}
	if err := f.h.SetLock(false); err != nil {
		t.Fatal(err)
	}
	if code, body := f.do("POST", "/registry/add", f.add(introduced)); code != http.StatusOK {
		t.Fatalf("introduction refused after unlock: %d %s", code, body)
	}
	// Taking back: only the introducer's own addition.
	remove := func(pin, node, by string) (int, []byte) {
		raw, _ := json.Marshal(map[string]string{"pin": pin, "node": node, "by": by})
		return f.do("POST", "/registry/remove-introduced", raw)
	}
	if code, body := remove(first.Fingerprint, first.NodeID, introduced.Fingerprint); code != http.StatusOK || !strings.Contains(string(body), "false") {
		t.Fatalf("an administrator's pairing was removable: %d %s", code, body)
	}
	if code, _ := remove(first.Fingerprint, first.NodeID, ""); code == http.StatusOK {
		t.Fatal("removal without an introducer accepted")
	}
	if code, body := remove(introduced.Fingerprint, introduced.NodeID, first.Fingerprint); code != http.StatusOK || !strings.Contains(string(body), "true") {
		t.Fatalf("introduction not taken back: %d %s", code, body)
	}
	if peers, _ := federation.Peers(f.h.StateDir); len(peers) != 1 {
		t.Fatalf("registry after removal: %v", peers)
	}
}

// State the network process may hand over: the waiting requests (bounded
// JSON) and a private cluster address before the first pairing.
func TestHelperStoresOnlyBoundedState(t *testing.T) {
	f := newFixture(t)
	if code, _ := f.do("PUT", "/state/pairing", []byte(`{"in":[]}`)); code != http.StatusOK {
		t.Fatal("pairing state refused")
	}
	st, err := os.Lstat(filepath.Join(f.h.StateDir, federation.PairingFile))
	if err != nil || st.Mode().Perm() != 0o600 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatalf("pairing state file: %v %v", st, err)
	}
	if code, _ := f.do("PUT", "/state/pairing", []byte("not json")); code == http.StatusOK {
		t.Fatal("pairing state that is not JSON stored")
	}
	if code, _ := f.do("PUT", "/state/pairing", append([]byte(`"`), append(bytes.Repeat([]byte("a"), maxPairingFile), '"')...)); code == http.StatusOK {
		t.Fatal("oversized pairing state stored")
	}
	for _, addr := range []string{"8.8.8.8:9443", "example.org:9443", "10.0.0.5", "10.0.0.5:0", "/etc/passwd", ""} {
		if code, _ := f.do("PUT", "/state/address", []byte(addr)); code == http.StatusOK {
			t.Errorf("address %q stored", addr)
		}
	}
	if code, body := f.do("PUT", "/state/address", []byte("10.0.0.5:9443")); code != http.StatusOK {
		t.Fatalf("private address refused: %d %s", code, body)
	}
	if got := federation.ListenAddress(f.h.MirrorDir, ""); got != "10.0.0.5:9443" {
		t.Fatalf("address copy = %q", got)
	}
	// Once paired, the address is the administrator's to change.
	if code, _ := f.do("POST", "/registry/add", f.add(otherPeer(t, 6))); code != http.StatusOK {
		t.Fatal("peer refused")
	}
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.9:9443")); code == http.StatusOK {
		t.Fatal("address changed after pairing")
	}
	// A planted link in the working folder is replaced, not followed.
	target := filepath.Join(filepath.Dir(f.h.StateDir), "target")
	testutil.WriteFile(t, target, "untouched")
	copyOf := filepath.Join(f.h.MirrorDir, federation.RegistryFile)
	if err := os.Remove(copyOf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, copyOf); err != nil {
		t.Fatal(err)
	}
	if err := f.h.Refresh(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "untouched" {
		t.Fatal("a link in the working folder was followed")
	}
	if st, _ := os.Lstat(copyOf); st == nil || !st.Mode().IsRegular() {
		t.Fatal("the planted link was not replaced")
	}
}

// Control requests are relayed only for a caller in the main process's own
// registry, and the caller's name cannot be smuggled further.
func TestHelperChecksTheControlCaller(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 6)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal("peer refused")
	}
	stranger := otherPeer(t, 7)
	for name, header := range map[string][]string{
		"no caller":       nil,
		"unknown caller":  {CallerHeader, stranger.NodeID},
		"this server":     {CallerHeader, f.id.NodeID},
		"local console":   {CallerHeader, "local-console"},
		"empty caller":    {CallerHeader, ""},
		"padded caller":   {CallerHeader, " " + peer.NodeID},
		"fingerprint":     {CallerHeader, peer.Fingerprint},
		"two node IDs":    {CallerHeader, peer.NodeID + "," + peer.NodeID},
		"administrator":   {CallerHeader, "administrator"},
		"upper case node": {CallerHeader, strings.ToUpper(peer.NodeID)},
	} {
		if code, _ := f.do("POST", "/control/command", []byte("{}"), header...); code != http.StatusForbidden {
			t.Errorf("%s: answered %d", name, code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("control reached without an enrolled caller: %v", f.calls)
	}
	if code, _ := f.do("POST", "/control/command", []byte("{}"), CallerHeader, peer.NodeID); code != http.StatusOK {
		t.Fatal("enrolled caller refused")
	}
	if len(f.calls) != 1 || f.calls[0] != peer.NodeID+" /v1/control/command " {
		t.Fatalf("relayed as %q", f.calls)
	}
	for _, path := range []string{"/control/", "/control/../write/unlock", "/control/a//b"} {
		before := len(f.calls)
		f.do("POST", path, nil, CallerHeader, peer.NodeID)
		if len(f.calls) != before {
			t.Errorf("%s reached the control code", path)
		}
	}
}

func TestHelperNotificationsAreBoundedText(t *testing.T) {
	f := newFixture(t)
	raw, _ := json.Marshal(map[string]string{"title": "Pair\x1b[31m<b>ing</b>\n", "message": strings.Repeat("m", 5000)})
	if code, _ := f.do("POST", "/notify", raw); code != http.StatusOK {
		t.Fatal("notification refused")
	}
	if len(f.notes) != 1 || strings.ContainsAny(f.notes[0], "\x1b<>\n") || len(f.notes[0]) > maxTitle+maxMessage+1 {
		t.Fatalf("notification passed on as %q", f.notes)
	}
	if code, _ := f.do("POST", "/notify", []byte(`{"title":"x","command":"reboot"}`)); code == http.StatusOK {
		t.Fatal("notification with unknown fields accepted")
	}
}

// What the launch does when the agent runs as root: the given user and
// group, and an empty supplementary group list. Not root: no change.
func TestLaunchAttributes(t *testing.T) {
	attr := Attributes(&Owner{UID: 60931, GID: 60931})
	if c := attr.Credential; c == nil || c.Uid != 60931 || c.Gid != 60931 || c.Groups == nil || len(c.Groups) != 0 || c.NoSetGroups {
		t.Fatalf("credential = %+v", attr.Credential)
	}
	if Attributes(nil).Credential != nil {
		t.Fatal("a user change was planned without an owner")
	}
	cmd := Command(`{"dir":"/x"}`, &Owner{UID: 60931, GID: 60931}, os.Stdin, os.Stdin, nil)
	if len(cmd.Env) != 1 || !strings.HasPrefix(cmd.Env[0], EnvSpec+"=") || cmd.Dir != "/" || len(cmd.ExtraFiles) != 2 ||
		cmd.Stdin != nil || cmd.Stdout != nil || fmt.Sprint(cmd.Args) != "[nodecontrold network]" {
		t.Fatalf("command = %+v", cmd)
	}
	dir := testutil.TempDir(t)
	status := filepath.Join(dir, "status")
	testutil.WriteFile(t, status, "Name:\tx\nNoNewPrivs:\t1\nSeccomp:\t0\n")
	if set, err := noNewPrivs(status); err != nil || !set {
		t.Fatal(set, err)
	}
	testutil.WriteFile(t, status, "Name:\tx\nNoNewPrivs:\t0\n")
	if set, err := noNewPrivs(status); err != nil || set {
		t.Fatal(set, err)
	}
	testutil.WriteFile(t, status, "Name:\tx\n")
	if _, err := noNewPrivs(status); err == nil {
		t.Fatal("a status file without the line was accepted")
	}
}

func TestLockedHelperRefusesDiscoveryAndNewPairingMessages(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 6)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal(code)
	}
	if err := f.h.SetLock(true); err != nil {
		t.Fatal(err)
	}
	// A different setting in the child must not change the parent's policy.
	if err := federation.SetPairingLock(f.h.MirrorDir, false); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"proto":"mos-nodecontrol/discover/1","type":"announce"}`,
		`{"proto":"mos-nodecontrol/pair/1","type":"request"}`,
		`{"proto":"mos-nodecontrol/pair/1","type":"challenge"}`,
		`{"proto":"mos-nodecontrol/pair/1","type":"approved","to":"` + otherPeer(t, 7).Fingerprint + `"}`,
	} {
		if code, _ := f.do("POST", "/sign/message", []byte(body)); code != http.StatusForbidden {
			t.Fatal("expected refusal", code)
		}
	}
	if code, _ := f.do("POST", "/sign/message", []byte(`{"proto":"mos-nodecontrol/pair/1","type":"approved","to":"`+peer.Fingerprint+`"}`)); code != http.StatusOK {
		t.Fatal("cannot finish an approved link", code)
	}
}
