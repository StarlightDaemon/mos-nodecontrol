package control

import (
	"strings"
	"testing"
)

// A Compose project that shares a network with a container across the move
// boundary is refused in the plan, with both containers named (OL-066).
func TestSharedNetworkTie(t *testing.T) {
	for _, reason := range []string{
		"Compose mapping: container web in this project uses the network of gluetun; a container that shares another container's network cannot be moved without it",
		"container vpn-client on this server uses the network of compose_site-web-1 in this project; moving the project would leave it without a network",
	} {
		tie := composeTie(reason)
		if !tie.Refused || tie.Class != "local" {
			t.Fatalf("tie %+v must block as a local tie", tie)
		}
		if !strings.Contains(tie.What, "uses the network of") || strings.HasPrefix(tie.What, "Compose mapping") {
			t.Fatalf("the tie names both containers: %q", tie.What)
		}
		if !strings.Contains(tie.Fix, "moving such a pair together is not built yet") || strings.Contains(tie.Fix, "OL-") {
			t.Fatalf("the tie says what to do: %q", tie.Fix)
		}
	}
}
