package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/google/uuid"
)

func task(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: nodecontrold task refresh REQUEST_UUID | show TASK_UUID | cancel TASK_UUID")
	}
	id, err := uuid.Parse(args[1])
	if err != nil {
		return errors.New("invalid UUID")
	}
	method, path, key := http.MethodGet, "/tasks/"+id.String(), ""
	switch args[0] {
	case "refresh":
		method, path, key = http.MethodPost, "/tasks/inventory", id.String()
	case "cancel":
		method, path = http.MethodPost, path+"/cancel"
	case "show":
	default:
		return errors.New("unknown task operation")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := health.Request(ctx, cfg.SocketPath(), method, path, key)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(out)
	return err
}

func controlInventory(scope, action string) error {
	var body io.Reader
	switch action {
	case "unlock":
		st, err := os.Stdin.Stat()
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeCharDevice != 0 {
			return errors.New("supply hidden input through a pipe")
		}
		body = io.LimitReader(os.Stdin, 4098)
	case "forget":
	default:
		return errors.New("usage: nodecontrold inventory unlock | forget")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = health.RequestBody(ctx, cfg.SocketPath(), http.MethodPost, "/"+scope+"/"+action, "", body)
	return err
}

func adopt(id string) error {
	u, err := uuid.Parse(id)
	if err != nil {
		return err
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = health.Request(ctx, cfg.SocketPath(), "POST", "/adopt/"+u.String(), "")
	return err
}

func console(args []string) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	path := "/control"
	var data []byte
	if args[0] == "approve-browser" {
		if len(args) != 2 {
			return errors.New("expected public browser key")
		}
		raw, e := base64.RawURLEncoding.DecodeString(args[1])
		if e != nil || len(raw) != 65 {
			return errors.New("invalid browser key")
		}
		path = "/browser/approve/" + args[1]
	} else {
		q, e := control.Parse(args)
		if e != nil {
			return e
		}
		data, err = json.Marshal(q)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := health.RequestBody(ctx, cfg.SocketPath(), "POST", path, "", bytes.NewReader(data))
	if err == nil {
		_, err = os.Stdout.Write(out)
	}
	return err
}
