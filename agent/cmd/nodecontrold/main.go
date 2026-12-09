// Command nodecontrold is the MOS NodeControl node agent.
//
// It is started detached by the plugin's mos_start hook. It keeps a persistent
// node identity and answers health queries on a Unix socket.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/agent"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/version"
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) == 2 && os.Args[1] == "network" {
		// The unprivileged network process, started by the agent itself
		// (docs/PRIVSEP.md).
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		if err := agent.NetworkMain(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "nodecontrold network:", err)
			return 1
		}
		return 0
	}
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		if err := adminCommand(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "nodecontrold:", err)
			return 1
		}
		return 0
	}
	showVersion := flag.Bool("version", false, "print the version and exit")
	foreground := flag.Bool("foreground", false, "keep stdin, stdout and stderr (default: redirect them to /dev/null)")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return 0
	}

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nodecontrold:", err)
		return 1
	}
	if !*foreground {
		// MOS pipes the boot hook's output to logger; an agent that kept those
		// descriptors would stop the boot script from ever finishing.
		if err := detachStdio(); err != nil {
			fmt.Fprintln(os.Stderr, "nodecontrold:", err)
			return 1
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	reopen := make(chan struct{}, 1)
	go func() {
		for range hup {
			select {
			case reopen <- struct{}{}:
			default:
			}
		}
	}()

	for {
		err = agent.Run(ctx, cfg, agent.Options{ReopenLog: reopen, Split: cfg.Privsep})
		if !errors.Is(err, agent.ErrReconfigure) || ctx.Err() != nil {
			break
		}
		cfg, err = config.Load(os.Getenv)
		if err != nil {
			break
		}
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, agent.ErrAlreadyRunning):
		return 0 // starting twice is harmless
	default:
		fmt.Fprintln(os.Stderr, "nodecontrold:", err)
		return 1
	}
}

func adminCommand(args []string) error {
	switch args[0] {
	case "register":
		return registerProfile(args[1:])
	case "approve-browser", "control":
		return console(args)
	case "may-start":
		return mayStart(args[1:])
	case "gates":
		if len(args) == 1 {
			return gates(os.Stdout)
		}
	case "verify-archive":
		return verifyArtifact(args[1:])
	case "preflight", "evacuation-plan":
		if len(args) == 1 {
			return preflight(args[0])
		}
	case "adopt":
		if len(args) == 2 {
			return adopt(args[1])
		}
	case "inventory", "write":
		if len(args) == 2 {
			return controlInventory(args[0], args[1])
		}
	case "task":
		return task(args[1:])
	case "peers":
		return peers(args[1:], os.Stdin, os.Stdout)
	case "pair":
		return pair(args[1:], os.Stdout)
	}
	return errors.New("expected peers, pair, inventory, task, may-start, gates, verify-archive, preflight or evacuation-plan")
}

// detachStdio points descriptors 0, 1 and 2 at /dev/null.
func detachStdio() error {
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	for fd := 0; fd <= 2; fd++ {
		if err := syscall.Dup3(int(null.Fd()), fd, 0); err != nil {
			return err
		}
	}
	return nil
}
