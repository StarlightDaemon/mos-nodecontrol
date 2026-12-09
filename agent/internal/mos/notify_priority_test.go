package mos

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A failed task is sent with "alert", which MOS's notifier forwards to the
// operator's providers by default; "high" was not (HARDENING H5).
func TestTaskNoticePriorities(t *testing.T) {
	socket := filepath.Join(testutil.TempDir(t), "n.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan map[string]string, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var m map[string]string
			_ = json.NewDecoder(c).Decode(&m)
			c.Close()
			got <- m
		}
	}()
	for state, want := range map[string]string{"failed": "alert", "succeeded": "normal"} {
		if err := Notify(context.Background(), socket, "7", "move", state); err != nil {
			t.Fatal(err)
		}
		if m := <-got; m["priority"] != want || m["message"] != "move "+state+" (task 7)" {
			t.Fatalf("%s: %v", state, m)
		}
	}
}
