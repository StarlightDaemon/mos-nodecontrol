package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
)

// NetworkMain is the entry point of the network process (nodecontrold
// network). It refuses to run as root, makes sure it can never regain
// privileges, and then serves until the main process goes away.
func NetworkMain(ctx context.Context) error {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		return errors.New("the network process must not run as root")
	}
	var spec networkSpec
	if err := json.Unmarshal([]byte(os.Getenv(privsep.EnvSpec)), &spec); err != nil || spec.Dir == "" {
		return errors.New("the network process is started by the agent, not by hand")
	}
	if err := privsep.LockDown(spec.Dir); err != nil {
		return err
	}
	// One fixed line for the main process: confined to its folder or not.
	fmt.Fprintln(os.Stderr, privsep.Confinement())
	helper, serve, err := privsep.Links()
	if err != nil {
		return err
	}
	return RunNetwork(ctx, spec, helper, serve, Options{}, os.Stderr)
}

var nodeIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// RunNetwork is the network process: the listener, discovery and pairing,
// with every privileged need sent to the main process over helper. It
// returns when ctx ends or the main process closes serve.
func RunNetwork(ctx context.Context, spec networkSpec, helper, serve *privsep.Link, opts Options, logTo io.Writer) error {
	defer helper.Close()
	defer serve.Close()
	log := slog.New(slog.NewTextHandler(logTo, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{} // the main process stamps each line
		}
		return a
	}}))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	client := privsep.NewClient(helper)
	overview := federation.NewOverview(spec.Dir, client.Report)
	overview.Keys, overview.Registry = client, client
	overview.Local, overview.MetricsFrom = client.Node, client.Metrics
	overview.View = client.View
	overview.Saved, overview.Control = client.Saved, client.Control
	overview.Activity, overview.Audit = client.Activity, client.Audit
	overview.Storage = client.Storage
	overview.Alerting = func() bool { return client.Facts().Alerts }
	overview.Address = func() string { return federation.ListenAddress(spec.Dir, spec.PeerListen) }
	if opts.Network != nil {
		overview.Net = *opts.Network
	}
	overview.Net.Save = client.SaveAddress
	overview.Listen = opts.Listen
	overview.UseDialer(opts.Dial)

	identified := func() bool { return client.Facts().NodeID != "" }
	side := newNetSide(ctx, ctx, overview, netOptions{
		Dir: spec.Dir, PeerListen: spec.PeerListen, LAN: spec.LAN, Discovery: spec.Discovery,
		AcceptIntroductions: spec.AcceptIntroductions, OpenDiscovery: opts.OpenDiscovery, AddressCheck: opts.AddressCheck,
		LongCode: spec.LongCode,
		Compatible: func() bool {
			f := client.Facts()
			return f.MOSVersion != nil && mos.Compatible(*f.MOSVersion)
		},
		Identified: identified, Notify: client.Notify,
		Log:  func(msg string, args ...any) { log.Info(msg, args...) },
		Warn: func(msg string, args ...any) { log.Warn(msg, args...) },
	})

	// The node may not have its identity yet (first start, pool not
	// mounted). Look again now and then, and at once when the main process
	// says something changed.
	kick := make(chan struct{}, 1)
	started := make(chan struct{})
	go func() {
		for wait := 2 * time.Second; !identified(); wait = min(10*time.Second, 2*wait) {
			select {
			case <-ctx.Done():
				return
			case <-kick:
			case <-time.After(wait):
			}
		}
		close(started)
		side.Start(ctx)
	}()

	m := http.NewServeMux()
	side.Routes(m, func() error { return nil }) // the main process checked already
	m.HandleFunc("POST /peers/reload", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-started:
			side.Reload()
		default:
			select {
			case kick <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	m.HandleFunc("POST /wake", serveWake(side))
	m.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(side.DiscoveryStatus())
	})
	m.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		results, err := side.Ping(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(results)
	})
	m.HandleFunc("GET /observe", func(w http.ResponseWriter, r *http.Request) {
		// within: how long the main process still waits, in milliseconds.
		// The observation ends then and answers with what it has; a server
		// that has not answered by then is not reachable.
		ctx := r.Context()
		if v := r.URL.Query().Get("within"); v != "" {
			ms, err := strconv.Atoi(v)
			if err != nil || ms < 1 || ms > 3000 {
				http.Error(w, "invalid time limit", http.StatusBadRequest)
				return
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
			defer cancel()
		}
		observations, err := side.Observe(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(observations)
	})
	// A control request from the main process to one enrolled server. This
	// process adds the mutual TLS; the answer goes back as it came.
	m.HandleFunc("/peer/{id}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		id, rest := r.PathValue("id"), r.PathValue("rest")
		if !nodeIDPattern.MatchString(id) || rest == "" || strings.Contains(rest, "..") {
			http.NotFound(w, r)
			return
		}
		peer, base, err := overview.Client(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		target, err := url.Parse(base + rest)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		target.RawQuery = r.URL.RawQuery
		proxy := httputil.ReverseProxy{
			Transport:     peer.Transport,
			FlushInterval: -1,
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL, p.Out.Host = target, target.Host
				p.Out.Header.Del("Forwarded")
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				http.Error(w, "the other server could not be reached: "+err.Error(), http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})

	srv := &http.Server{Handler: m, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(serve) }()
	log.Info("ready", "lan", spec.LAN)
	var result error
	select {
	case <-ctx.Done():
	case err := <-served:
		// The main process closed the channel or died: nothing left to do.
		if !errors.Is(err, http.ErrServerClosed) {
			log.Info("main process gone; stopping")
		}
	}
	cancel()
	_ = srv.Close()
	side.Stop()
	return result
}
