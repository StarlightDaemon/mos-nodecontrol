package control

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"sync"
	"time"
)

// MOS plugin queries do not carry a verifiable individual user identity to
// the binary. The console approves the public key of one browser tab.
type browserSession struct {
	mu     sync.Mutex
	public *ecdsa.PublicKey
	until  time.Time
	actor  string
}

func (s *Service) Approve(w http.ResponseWriter, r *http.Request) {
	raw, e := base64.RawURLEncoding.DecodeString(r.PathValue("key"))
	if e != nil || len(raw) != 65 {
		write(w, nil, errors.New("invalid browser public key"))
		return
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), raw)
	if x == nil {
		write(w, nil, errors.New("invalid P-256 point"))
		return
	}
	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	s.browser.public = &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	s.browser.until = time.Now().Add(time.Hour)
	s.browser.actor = fmt.Sprintf("browser-%x", sha256.Sum256(raw))
	write(w, s.browser.actor, nil)
}
func (s *Service) Browser(w http.ResponseWriter, r *http.Request) {
	var packet struct {
		Message   string `json:"message"`
		Signature string `json:"signature"`
	}
	if e := decode(http.MaxBytesReader(w, r.Body, 8192), &packet); e != nil {
		write(w, nil, e)
		return
	}
	data, e := base64.RawURLEncoding.DecodeString(packet.Message)
	sig, err := base64.RawURLEncoding.DecodeString(packet.Signature)
	if e != nil || err != nil || len(sig) != 64 {
		http.Error(w, "invalid signed request", 403)
		return
	}
	hash := sha256.Sum256(data)
	s.browser.mu.Lock()
	actor := s.browser.actor
	ok := s.browser.public != nil && time.Now().Before(s.browser.until) && ecdsa.Verify(s.browser.public, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
	s.browser.mu.Unlock()
	if !ok {
		http.Error(w, "approve this browser key at the node console", 403)
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", "/control", bytes.NewReader(data))
	s.command(actor, true, w, req)
}
