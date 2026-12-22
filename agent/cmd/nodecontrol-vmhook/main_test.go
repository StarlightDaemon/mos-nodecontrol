package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

func TestNotificationsWorkWithoutMOSOrCatalog(t *testing.T) {
	for _, args := range [][]string{{"guest", "started", "begin", "-"}, {"guest", "reconnect", "begin", "-"}, {"guest", "stopped", "end", "-"}, {"guest", "release", "end", "failed"}} {
		input := strings.NewReader("<private/>")
		var output bytes.Buffer
		if run(args, input, &output) != 0 || output.Len() != 0 || input.Len() != 0 {
			t.Fatal("disrupted running VM or emitted output", args[1])
		}
	}
}

func TestDenialHidesNativeInput(t *testing.T) {
	cases := [][]string{nil, {"private-guest", "restore", "begin", "-"}, {"private-guest", "migrate", "begin", "-"}, {"private-guest", "attach", "begin", "-"}, {"private-guest", "prepare", "begin", "--config"}, {"private-guest", "start", "end", "-"}}
	// A non-root test can also check real startup arguments. This path
	// must fail before reading MOS configuration or any host state.
	if os.Geteuid() != 0 {
		cases = append(cases, []string{"private-guest", "prepare", "begin", "-"}, []string{"private-guest", "start", "begin", "-"})
	}
	for _, args := range cases {
		var output bytes.Buffer
		if run(args, strings.NewReader("<private/>"), &output) != 1 || output.String() != vmguard.ErrLaunch.Error()+"\n" {
			t.Fatal("unknown event, user input or native detail in refusal")
		}
	}
}
