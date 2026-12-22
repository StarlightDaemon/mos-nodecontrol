package control

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

type browserMOS func(*http.Request) (*http.Response, error)

func (fn browserMOS) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func encryptRequest(t *testing.T, s *Service, req desktopRequest) sealed {
	t.Helper()
	reply := httptest.NewRecorder()
	s.Challenge(reply, httptest.NewRequest("GET", "/desktop/challenge", nil))
	var server string
	must(t, json.Unmarshal(reply.Body.Bytes(), &server))
	raw, e := wire.DecodeString(server)
	must(t, e)
	pub, e := ecdh.P256().NewPublicKey(raw)
	must(t, e)
	key, e := ecdh.P256().GenerateKey(rand.Reader)
	must(t, e)
	bits, e := key.ECDH(pub)
	must(t, e)
	hash := sha256.Sum256(bits)
	block, e := aes.NewCipher(hash[:])
	must(t, e)
	aead, e := cipher.NewGCM(block)
	must(t, e)
	iv := make([]byte, aead.NonceSize())
	_, e = rand.Read(iv)
	must(t, e)
	b, e := json.Marshal(req)
	must(t, e)
	return sealed{server, wire.EncodeToString(key.PublicKey().Bytes()), wire.EncodeToString(iv), wire.EncodeToString(aead.Seal(nil, iv, b, nil))}
}
func callDesk(t *testing.T, s *Service, p sealed) *httptest.ResponseRecorder {
	b, e := json.Marshal(p)
	must(t, e)
	r := httptest.NewRecorder()
	s.Desktop(r, httptest.NewRequest("POST", "/desktop", bytes.NewReader(b)))
	return r
}
func TestMOSBrowserEnrollment(t *testing.T) {
	a, b := newPeer(t, 3), newPeer(t, 4)
	claims, _ := json.Marshal(map[string]any{"id": "test-admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	session := "fixture." + wire.EncodeToString(claims) + ".valid"
	for _, n := range []testPeer{a, b} {
		n.s.Config.PeerListen = n.address
		n.s.Write.Forget()
		transport := browserMOS(func(req *http.Request) (*http.Response, error) {
			code := 403
			if req.Header.Get("Authorization") == "Bearer "+session {
				code = 200
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})
		n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
		n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
	}
	invoke := func(n testPeer, req desktopRequest) (*httptest.ResponseRecorder, sealed) {
		if req.Token == "" {
			req.Token = session
		}
		p := encryptRequest(t, n.s, req)
		return callDesk(t, n.s, p), p
	}
	denied, _ := invoke(a, desktopRequest{Action: "enable", Token: session + "invalid"})
	if denied.Code != 403 {
		t.Fatal(denied.Code)
	}
	refused, _ := invoke(a, desktopRequest{Action: "enable"})
	if refused.Code == 200 || a.s.Write.Available() {
		t.Fatal("enabled before discovery")
	}
	var last string
	for _, n := range []testPeer{a, b} {
		remote := a
		if n.id == a.id {
			remote = b
		}
		result, p := invoke(n, desktopRequest{Action: "invite", Pin: remote.id.Fingerprint})
		if result.Code != 200 {
			t.Fatal(result.Body.String())
		}
		if callDesk(t, n.s, p).Code == 200 {
			t.Fatal("replayed command")
		}
		must(t, json.Unmarshal(result.Body.Bytes(), &last))
		result, _ = invoke(remote, desktopRequest{Action: "accept", Pin: n.id.Fingerprint, Invite: last})
		if result.Code != 200 {
			t.Fatal(result.Body.String())
		}
		result, _ = invoke(remote, desktopRequest{Action: "accept", Pin: n.id.Fingerprint, Invite: last})
		if result.Code != 200 {
			t.Fatal("one-sided pairing retry failed")
		}
	}
	peers, e := federation.Peers(a.s.Config.StateDir)
	must(t, e)
	if len(peers) != 1 || a.s.Write.Available() {
		t.Fatal("pairing changed write access or enrollment missing")
	}
	for _, action := range []string{"discover", "enable", "lock"} {
		r, _ := invoke(a, desktopRequest{Action: action})
		if r.Code != 200 {
			t.Fatal(r.Body.String())
		}
	}
	a.s.clientFor = func(string) (*http.Client, string, error) { return nil, "", errors.New("fixture peer offline") }
	waitFor(t, func() bool { _, e := a.s.Jobs.Busy(); return e == nil })
	r, _ := invoke(a, reviewedRemoval(t, func(q desktopRequest) *httptest.ResponseRecorder { answer, _ := invoke(a, q); return answer }, b, false))
	if r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	peers, e = federation.Peers(a.s.Config.StateDir)
	must(t, e)
	if len(peers) != 0 {
		t.Fatal("revoke failed")
	}
}

func TestFirstPoolBeforeNodeIdentity(t *testing.T) {
	n := newPeer(t, 9)
	cfg := *n.s.Config
	setup := Service{Config: &cfg}
	setup.Config.NeedsPoolSetup = true
	setup.Config.SettingsPath = filepath.Join(n.s.Config.StateDir, "settings.json")
	testutil.WriteFile(t, setup.Config.SettingsPath, `{"logPool":"","notifyTasks":true}`)
	expected := n.s.Config.PoolMountPath()
	setup.Config.LogPool = ""
	list, e := setup.setupPools()
	must(t, e)
	if len(list) != 1 || list[0] != "pool" {
		t.Fatal(list)
	}
	if e = setup.firstPool("missing"); e == nil {
		t.Fatal("accepted an unmounted pool")
	}
	must(t, setup.firstPool("pool"))
	raw, e := os.ReadFile(setup.Config.SettingsPath)
	must(t, e)
	var result struct {
		StateDir, LogPool string
		NotifyTasks       bool
	}
	must(t, json.Unmarshal(raw, &result))
	if result.StateDir != filepath.Join(expected, ".mos-nodecontrol", "identity") || result.LogPool != "pool" || !result.NotifyTasks {
		t.Fatal(result)
	}
	must(t, os.WriteFile(filepath.Join(result.StateDir, "existing"), []byte("marker"), 0600))
	if setup.firstPool("pool") == nil {
		t.Fatal("accepted a pool with existing identity data")
	}
}
