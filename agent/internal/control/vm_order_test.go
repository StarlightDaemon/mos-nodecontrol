package control

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

func TestVMOrderTicketsBindActorAndBoundMemory(t *testing.T) {
	var b vmOrderBook
	now := time.Now()
	actor := uuid.NewString()
	m := vmOrderMessage{Version: 1, Action: "review", Request: uuid.NewString(), Reference: strings.Repeat("1", 64)}
	var preview vmguard.StoppedReview
	first, err := b.save(actor, m, preview, now)
	must(t, err)
	if again, err := b.save(actor, m, preview, now.Add(time.Minute)); err != nil || again != first {
		t.Fatal("review extended or replaced")
	}
	other := m
	other.Reference = strings.Repeat("2", 64)
	if _, err = b.save(actor, other, preview, now); err == nil {
		t.Fatal("request reused")
	}
	check := m
	check.Action = "check"
	check.Ticket = first
	if !check.valid() || b.checked(uuid.NewString(), check, now) {
		t.Fatal("actor not checked")
	}
	if b.checked(actor, check, now.Add(reviewLifetime)) {
		t.Fatal("expired review accepted")
	}
	for range 7 {
		next := m
		next.Request = uuid.NewString()
		_, err = b.save(actor, next, preview, now)
		must(t, err)
	}
	next := m
	next.Request = uuid.NewString()
	if _, err = b.save(actor, next, preview, now); err == nil {
		t.Fatal("unbounded member")
	}
	for range maxReviews - 8 {
		_, err = b.save(uuid.NewString(), next, preview, now)
		must(t, err)
	}
	if _, err = b.save(uuid.NewString(), next, preview, now); err == nil {
		t.Fatal("unbounded approvals")
	}
	if _, err = b.save(actor, next, preview, now.Add(reviewLifetime)); err != nil || len(b.approvals) != 1 {
		t.Fatal("expired reviews retained")
	}
}

func TestVMOrderConfirmationRequiresCompletedCheckAndSingleWinner(t *testing.T) {
	var b vmOrderBook
	now := time.Now()
	actor := uuid.NewString()
	m := vmOrderMessage{Version: 1, Action: "review", Request: uuid.NewString(), Reference: strings.Repeat("1", 64)}
	ticket, err := b.save(actor, m, vmguard.StoppedReview{}, now)
	must(t, err)
	m.Ticket = ticket
	m.Action = "confirm"
	if _, err = b.find(actor, m, now); err == nil {
		t.Fatal("confirmed before checking")
	}
	m.Action = "check"
	if b.checked(actor, m, now) {
		t.Fatal("revived a consumed review")
	}
	m.Ticket, err = b.save(actor, m, vmguard.StoppedReview{}, now)
	must(t, err)
	if !b.checked(actor, m, now) {
		t.Fatal("failed to record checks")
	}
	m.Action = "confirm"
	for _, field := range []string{"actor", "ticket", "reference", "request"} {
		sender, bad := actor, m
		switch field {
		case "actor":
			sender = uuid.NewString()
		case "ticket":
			bad.Ticket = uuid.NewString()
		case "reference":
			bad.Reference = strings.Repeat("3", 64)
		case "request":
			bad.Request = uuid.NewString()
		}
		if _, err = b.find(sender, bad, now); err == nil {
			t.Fatal("unbound confirmation", field)
		}
	}
	var group sync.WaitGroup
	var won atomic.Int32
	for range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := b.find(actor, m, now); err == nil {
				won.Add(1)
			}
		}()
	}
	group.Wait()
	if won.Load() != 1 || len(b.approvals) != 0 {
		t.Fatal("confirmation was not single-use")
	}
}
