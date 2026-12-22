// Command nodecontrol-vmhook is an uninstalled, closed-scope verifier.
// Packaging it or installing it into a host hook chain is not supported.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stderr))
}

func run(args []string, input io.Reader, diagnostic io.Writer) int {
	if vmguard.RunLaunchHook(args, input) != nil {
		fmt.Fprintln(diagnostic, vmguard.ErrLaunch)
		return 1
	}
	return 0
}
