package vmchannel

import (
	"bytes"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
)

func TestProofSeparation(t *testing.T) {
	binding := bytes.Repeat([]byte{1}, 32)
	seen := map[string]bool{}
	for _, domain := range []purpose{stopped, proposal, fence, liveProposal, liveReply, liveState, liveDisk} {
		if seen[domain.protocol] || seen[domain.exporter] || domain.protocol == "" || domain.exporter == "" {
			t.Fatal("shared protocol")
		}
		seen[domain.protocol], seen[domain.exporter] = true, true
		for _, source := range []bool{true, false} {
			p := domain.proof(source, binding)
			if seen[string(p)] || privsep.HandshakeInput(p) || federation.SignableMessage(p) {
				t.Fatal("unexpectedly shared signature domain")
			}
			seen[string(p)] = true
		}
	}
	if !bytes.Equal(stopped.proof(true, binding), append([]byte("mos-nodecontrol stopped VM approval v2\nsource\n"), binding...)) {
		t.Fatal("changed stopped VM proof")
	}
}
