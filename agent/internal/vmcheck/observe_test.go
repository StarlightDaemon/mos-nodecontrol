package vmcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestObserveVMRequiresStableLocalEvidence(t *testing.T) {
	p, data := simulated(t)
	key := "dominfo " + testID
	read := func(running bool) error {
		s, err := p.ObserveVM(t.Context(), "guest-a", testID, running)
		b, _ := json.Marshal(s)
		if string(b) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", s, s), "private-marker") {
			t.Fatal("local XML exposed")
		}
		if err == nil && (s.Inactive != sampleXML || (s.Active != "") != running) {
			t.Fatal("missing domain document")
		}
		if err != nil && (s.Inactive != "" || s.Active != "") {
			t.Fatal("partial evidence")
		}
		return err
	}
	if err := read(true); err != nil || read(false) == nil {
		t.Fatal("running query", err)
	}
	off := strings.NewReplacer("Id: 7", "Id: -", "running", "shut off").Replace(details)
	data[key] = off
	if err := read(false); err != nil || read(true) == nil {
		t.Fatal("stopped query", err)
	}
	for _, x := range [][2]string{
		{"guest-a", "other"}, {testID, strings.ToUpper(testID)}, {"Id: -", "Id: 7"}, {"shut off", "paused"},
		{"disable", "enable"}, {"Managed save: no", "Managed save: yes"}, {"Persistent: yes", "Persistent: no"},
		{"shut off", "shut off\nState: shut off"},
	} {
		data[key] = strings.Replace(off, x[0], x[1], 1)
		if read(false) == nil {
			t.Fatal("incorrect off state", x[0])
		}
	}
	for _, cmd := range []string{"snapshot-list", "checkpoint-list"} {
		k := cmd + " " + testID + " --name"
		data[k] = "external"
		data[key] = details
		if read(true) == nil {
			t.Fatal(cmd)
		}
		data[k] = ""
	}
	run := p.Run
	p.Run = func(ctx context.Context, args ...string) (string, error) {
		got, err := run(ctx, args...)
		if args[3] == "dominfo" {
			data[key] = strings.Replace(details, "Id: 7", "Id: 8", 1)
		}
		return got, err
	}
	if read(true) == nil {
		t.Fatal("a replacement instance was accepted")
	}
}

func TestObserveIncomingVMRequiresMigrationPause(t *testing.T) {
	p, data := simulated(t)
	guest := "dominfo " + testID
	reason := "domstate " + testID + " --reason"
	data[reason] = "paused (migrating)\n"
	read := func(want bool) {
		t.Helper()
		s, err := p.ObserveIncomingVM(t.Context(), "guest-a", testID)
		if want != (err == nil) || (want && (s.Instance != "7" || s.Active != sampleXML || s.Inactive != sampleXML)) ||
			(!want && (s.Active != "" || s.Inactive != "" || s.Instance != "")) {
			t.Fatal("unexpected incoming observation", want, err)
		}
	}
	read(false)
	data[guest] = strings.Replace(details, "running", "paused", 1)
	read(true)
	for _, running := range []bool{false, true} {
		if _, err := p.ObserveVM(t.Context(), "guest-a", testID, running); err == nil {
			t.Fatal("migration pause accepted for ordinary transition")
		}
	}
	for _, s := range []string{"", "paused", "paused (user)", "paused (I/O error)", "paused (post-copy)", "paused (migrating)\npaused (user)", "running (migrated)"} {
		data[reason] = s
		read(false)
	}
	data[reason] = "paused (migrating)"
	run := p.Run
	p.Run = func(ctx context.Context, args ...string) (string, error) {
		value, err := run(ctx, args...)
		if args[3] == "dumpxml" {
			data[reason] = "paused (user)"
		}
		return value, err
	}
	read(false)
}
