package privsep

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

var nodeIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// RegisterOutbound installs the network process's control proxy. The
// peer registry selects the only possible destination for a node ID.
func RegisterOutbound(m *http.ServeMux, overview *federation.Overview) {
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
}
