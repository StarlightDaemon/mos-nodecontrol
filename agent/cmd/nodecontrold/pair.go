package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
)

// pair is the console form of the page's pairing actions, for an
// administrator without a browser. It talks to the running agent.
//
//	nodecontrold pair list              servers found, requests and codes
//	nodecontrold pair scan              look for servers that do not announce
//	nodecontrold pair all               ask every unpaired server found
//	nodecontrold pair lock|unlock       refuse or accept new servers
//	nodecontrold pair request ADDRESS   ask the server at ADDRESS to pair
//	nodecontrold pair approve|decline|cancel REQUEST_ID
func pair(args []string, out io.Writer) error {
	usage := errors.New("usage: nodecontrold pair list | scan | all | lock | unlock | request ADDRESS | approve ID | decline ID | cancel ID")
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var reply []byte
	switch {
	case len(args) == 1 && args[0] == "list":
		reply, err = health.QueryPath(ctx, cfg.SocketPath(), "/discovery")
	case len(args) == 1 && args[0] == "scan":
		reply, err = send(ctx, cfg, map[string]string{"action": "scan"})
	case len(args) == 1 && (args[0] == "lock" || args[0] == "unlock"):
		reply, err = send(ctx, cfg, map[string]string{"action": args[0]})
	case len(args) == 1 && args[0] == "all":
		reply, err = send(ctx, cfg, map[string]string{"action": "all"})
	case len(args) == 2 && args[0] == "request":
		reply, err = send(ctx, cfg, map[string]string{"action": "request", "address": args[1]})
	case len(args) == 2 && (args[0] == "approve" || args[0] == "decline" || args[0] == "cancel"):
		reply, err = send(ctx, cfg, map[string]string{"action": args[0], "id": args[1]})
	default:
		return usage
	}
	if err != nil {
		return err
	}
	_, err = out.Write(reply)
	return err
}

func send(ctx context.Context, cfg *config.Config, body map[string]string) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return health.RequestBody(ctx, cfg.SocketPath(), http.MethodPost, "/pair", "", bytes.NewReader(b))
}
