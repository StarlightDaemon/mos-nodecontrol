package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
)

// The rest of F-01 (OL-041): a change of the notification settings is
// written to the activity record, and task results can be asked for in the
// Notifications section.

func TestSavingNotificationSettingsIsRecordedWhenTheyChange(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	watch := alerts.New()
	reloads := 0
	reload := func() {
		s, err := alerts.Load(cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		watch.Use(s, "")
		reloads++
	}
	reload()
	var entries []string
	record := func(kind, actor, subject, detail string) {
		entries = append(entries, kind+"|"+actor+"|"+subject+"|"+detail)
	}
	save := func(s alerts.Settings) error { return saveAlerts(cfg.StateDir, s, watch.Settings, reload, record) }

	if err := save(alerts.Settings{Peers: true, PoolPercent: 90}); err != nil {
		t.Fatal(err)
	}
	want := audit.AlertSettings + "|" + audit.Administrator + "||servers on, sender auto, pool 90, cpu off, memory off, pool missing off, tasks off"
	if len(entries) != 1 || entries[0] != want {
		t.Fatalf("first save: %q", entries)
	}
	// The same settings again: saved, in effect, nothing new in the record.
	if err := save(alerts.Settings{Peers: true, PoolPercent: 90, Send: alerts.SendAuto}); err != nil || len(entries) != 1 || reloads != 3 {
		t.Fatalf("unchanged save: %v %q %d", err, entries, reloads)
	}
	if err := save(alerts.Settings{Send: alerts.SendNever, CPUTemp: 85, MemoryPercent: 95, PoolMissing: true, Tasks: true}); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || !strings.HasSuffix(entries[1], "|servers off, sender never, pool off, cpu 85, memory 95, pool missing on, tasks on") {
		t.Fatalf("second save: %q", entries)
	}
	// A refused save changes nothing and records nothing.
	if err := save(alerts.Settings{PoolPercent: 5}); err == nil || len(entries) != 2 || !watch.Settings().Tasks {
		t.Fatalf("refused save: %v %q", err, entries)
	}
	// The words are short enough for the record and hold nothing but fixed
	// words and numbers.
	for _, e := range entries {
		detail := e[strings.LastIndex(e, "|")+1:]
		if len(detail) > 120 || strings.ContainsAny(detail, "/\\:@\"") {
			t.Fatalf("detail %q", detail)
		}
	}
	// The entry is one the record keeps.
	log := audit.New("run")
	log.Add(audit.AlertSettings, audit.Administrator, "", watch.Settings().Words())
	if got := log.Since("", 0, 10); len(got.Entries) != 1 || got.Entries[0].Kind != "alert-settings" {
		t.Fatalf("%+v", got)
	}
}

func TestTaskNoticesFromEitherSetting(t *testing.T) {
	off, on := &config.Config{}, &config.Config{NotifyTasks: true}
	if taskNotices(off, alerts.Settings{}) {
		t.Fatal("task notices with everything off")
	}
	if !taskNotices(off, alerts.Settings{Tasks: true}) {
		t.Fatal("the Notifications section's choice is ignored")
	}
	if !taskNotices(on, alerts.Settings{}) {
		t.Fatal("the older notifyTasks key stopped working")
	}
	// Task notices alone start no checks between servers and no limits.
	if s := (alerts.Settings{Tasks: true}); s.Any() || s.Local() {
		t.Fatal("task notices alone turned the once-a-minute checks on")
	}
}

// The settings file keeps its 0.9.15 form while task notices are off.
func TestTaskNoticeSettingIsLeftOutWhenOff(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := alerts.Save(cfg.StateDir, alerts.Settings{Peers: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(cfg.StateDir + "/" + alerts.File)
	if err != nil || strings.Contains(string(raw), "tasks") {
		t.Fatalf("%s %v", raw, err)
	}
	if err := alerts.Save(cfg.StateDir, alerts.Settings{Tasks: true}); err != nil {
		t.Fatal(err)
	}
	s, err := alerts.Load(cfg.StateDir)
	if err != nil || !s.Tasks || s.Peers {
		t.Fatalf("%+v %v", s, err)
	}
}
