package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Server serves the health report on a Unix socket.
type Server struct {
	path string
	ln   net.Listener
	srv  *http.Server
}

// Listen creates the Unix socket at path (mode 0600) and prepares a server
// that answers GET /health with report(). A stale socket file left by a dead
// process is replaced; anything else at path is an error. The caller must
// already hold the single-instance lock.
func Listen(path string, report func() Report, routes ...func(*http.ServeMux)) (*Server, error) {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	for _, register := range routes {
		register(mux)
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report())
	})
	return &Server{
		path: path,
		ln:   localAdminListener{Listener: ln, uid: uint32(os.Geteuid())},
		srv: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      10 * time.Second,
		},
	}, nil
}

// Serve blocks serving requests until Shutdown.
func (s *Server) Serve() error {
	err := s.srv.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops the server and removes the socket file.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.srv.Shutdown(ctx)
	_ = os.Remove(s.path)
	return err
}

// Query fetches the raw health JSON from the socket at path.
func Query(ctx context.Context, path string) ([]byte, error) {
	return QueryPath(ctx, path, "/health")
}

func QueryPath(ctx context.Context, path, endpoint string) ([]byte, error) {
	return Request(ctx, path, http.MethodGet, endpoint, "")
}

// Request sends a typed CLI operation over the restricted local socket.
func Request(ctx context.Context, path, method, endpoint, key string) ([]byte, error) {
	return RequestBody(ctx, path, method, endpoint, key, nil)
}

func RequestBody(ctx context.Context, path, method, endpoint, key string, body io.Reader) ([]byte, error) {
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialLocalPeer(ctx, path, uint32(os.Geteuid()))
			},
			DisableKeepAlives: true,
		},
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://nodecontrol"+endpoint, body)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("agent answered %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}
