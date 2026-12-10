package control

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// At most 16 open maintenance tickets in all, whatever the senders; an
// expired ticket makes room (CANDFIX round 2, R-12).
func TestRemoteTicketsSixteenInAll(t *testing.T) {
	s := &Service{}
	ask := func(actor string) (int, string) {
		rec := httptest.NewRecorder()
		s.answerTicket(actor, rec, httptest.NewRequest("POST", "/v1/control/maintenance-ticket", nil))
		return rec.Code, rec.Body.String()
	}
	for i := range maxTickets / ticketsEach {
		for range ticketsEach {
			if code, body := ask(fmt.Sprintf("node-%d", i)); code != 200 {
				t.Fatalf("ticket for node-%d: %d %s", i, code, body)
			}
		}
	}
	if code, body := ask("node-new"); code == 200 || !strings.Contains(body, "too many open maintenance requests") {
		t.Fatalf("a 17th open ticket: %d %s", code, body)
	}
	s.remote.mu.Lock()
	for k, tk := range s.remote.tickets {
		tk.expires = time.Now().Add(-time.Second)
		s.remote.tickets[k] = tk
		break
	}
	s.remote.mu.Unlock()
	if code, body := ask("node-new"); code != 200 {
		t.Fatalf("after one expired: %d %s", code, body)
	}
}
