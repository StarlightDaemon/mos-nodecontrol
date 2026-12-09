package main

import (
	"os"
	"strings"
	"testing"
)

// OL-063: the installed arrangement reports whether the network process is
// confined to its own folder; with Landlock in the kernel it must be.
func TestNetworkProcessReportsConfinement(t *testing.T) {
	a := startAgent(t, "{}")
	a.networkProcess(t)
	var got string
	eventually(t, "a confinement report", func() bool {
		r, err := a.report()
		got = r.NetworkConfinement
		return err == nil && got != ""
	})
	t.Logf("network_confinement = %q", got)
	if lsm, err := os.ReadFile("/sys/kernel/security/lsm"); err == nil && strings.Contains(string(lsm), "landlock") && !strings.HasPrefix(got, "landlock ABI ") {
		t.Fatalf("the kernel has Landlock but the network process reports %q", got)
	}
	switch {
	case strings.HasPrefix(got, "landlock ABI "):
	case got == "none: kernel has no Landlock":
		t.Log("this kernel has no Landlock; the report says so")
	default:
		t.Fatalf("network_confinement = %q", got)
	}
}
