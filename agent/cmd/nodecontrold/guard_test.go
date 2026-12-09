package main

import (
	"strings"
	"testing"
)

// A container that carries another container's start check (a copy, or a
// backup restored under another name) is refused before anything else is
// read (HARDENING H3).
func TestMayStartRefusesAnotherContainerName(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	t.Setenv("NODECONTROL_SETTINGS", "/nonexistent/settings.json")
	for _, env := range []string{"web2", "", "Web"} {
		t.Setenv("LXC_NAME", env)
		err := mayStart([]string{id, "web"})
		if err == nil || !strings.Contains(err.Error(), "carries the MOS NodeControl start check of container \"web\"") {
			t.Fatalf("LXC_NAME=%q: %v", env, err)
		}
	}
	for _, bad := range [][]string{{}, {id, "a b"}, {id, "web", "x"}, {id, "-web"}} {
		if err := mayStart(bad); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	// The right name goes on to the authority checks, which fail closed here.
	t.Setenv("LXC_NAME", "web")
	if err := mayStart([]string{id, "web"}); err == nil || strings.Contains(err.Error(), "carries") {
		t.Fatalf("matching name: %v", err)
	}
}
