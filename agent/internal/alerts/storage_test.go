package alerts

import (
	"strings"
	"testing"
	"time"
)

func storageRound(c *clock, sv *server, pools ...PoolStorage) {
	c.minute()
	sv.e.Tick(&Reading{Storage: pools}, nil)
}

func TestStaleParityNotice(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	sv := newServer(c, 1, Settings{ParityDays: 7})
	day := int64(86400)
	now := c.t.Unix()
	storageRound(c, sv, PoolStorage{Pool: "tank", Parity: true, LastSync: now - 6*day})
	if len(sv.notices) != 0 {
		t.Fatalf("a sync six days old was announced: %v", sv.notices)
	}
	// No sync known (logs gone after a restart) and a running operation are unknown.
	storageRound(c, sv, PoolStorage{Pool: "tank", Parity: true})
	storageRound(c, sv, PoolStorage{Pool: "tank", Parity: true, LastSync: now - 30*day, Running: true})
	storageRound(c, sv, PoolStorage{Pool: "media", LastSync: now - 30*day}) // no parity
	if len(sv.notices) != 0 {
		t.Fatalf("an unknown state was announced: %v", sv.notices)
	}
	storageRound(c, sv, PoolStorage{Pool: "tank", Parity: true, LastSync: now - 8*day})
	if len(sv.notices) != 1 || !strings.Contains(sv.notices[0], "Pool tank on nas-1 has had no successful parity sync for 8 days (limit 7 days).") {
		t.Fatalf("notices: %v", sv.notices)
	}
	active := sv.e.View().Active
	if len(active) != 1 || active[0].Key != "parity-tank" {
		t.Fatalf("active: %+v", active)
	}
	for i := 0; i < Goods; i++ {
		storageRound(c, sv, PoolStorage{Pool: "tank", Parity: true, LastSync: c.t.Unix()})
	}
	if len(sv.notices) != 2 || !strings.Contains(sv.notices[1], "has a recent parity sync again") {
		t.Fatalf("notices: %v", sv.notices)
	}
	if !strings.Contains(strings.Join(sv.record, " "), "alert-raised:server:parity-tank:parity") {
		t.Fatalf("record: %v", sv.record)
	}
}

func TestPoolForecastNotice(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	sv := newServer(c, 1, Settings{Forecast: true})
	storageRound(c, sv, PoolStorage{Pool: "tank", Rising: true, FullDays: 40})
	if len(sv.notices) != 0 {
		t.Fatalf("forty days was announced: %v", sv.notices)
	}
	storageRound(c, sv, PoolStorage{Pool: "tank", Rising: true, FullDays: 10})
	if len(sv.notices) != 1 || !strings.Contains(sv.notices[0], "Pool tank on nas-1 will be full in about 10 days") {
		t.Fatalf("notices: %v", sv.notices)
	}
	// The pool goes away: its condition goes with it.
	storageRound(c, sv)
	if len(sv.e.View().Active) != 0 {
		t.Fatalf("active: %+v", sv.e.View().Active)
	}
}

func TestStorageSettings(t *testing.T) {
	for _, days := range []int{-1, 91} {
		if _, err := (Settings{ParityDays: days}).Normal(); err == nil {
			t.Fatalf("%d days accepted", days)
		}
	}
	s, err := Settings{ParityDays: 14, Forecast: true}.Normal()
	if err != nil || !s.Local() || !strings.HasSuffix(s.Words(), ", parity 14, forecast on") {
		t.Fatalf("%+v %v %q", s, err, s.Words())
	}
	if w := (Settings{}).Words(); strings.Contains(w, "parity") || strings.Contains(w, "forecast") {
		t.Fatalf("words without the storage notices: %q", w)
	}
	// Turning a notice off forgets its conditions.
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	sv := newServer(c, 1, Settings{Forecast: true})
	storageRound(c, sv, PoolStorage{Pool: "tank", Rising: true, FullDays: 3})
	sv.e.Use(Settings{Version: 1, Send: SendAuto}, "")
	if len(sv.e.View().Active) != 0 {
		t.Fatal("a condition outlived its setting")
	}
}
