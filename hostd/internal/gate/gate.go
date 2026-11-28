// Package gate is what Tailscale Funnel publishes: it lets through only requests that carry the
// shared X-Sonare-Key, and forwards them to Piped (:443) or piped-proxy (:8443). It is the Go
// version of sonare-piped-backend/gate/default.conf.template, plus two things the backend's
// failover needs: a 503 while this phone is released, and X-Sonare-Host-Down on its own 502s.
package gate

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"
)

const (
	KeyHeader      = "X-Sonare-Key"
	HostDownHeader = "X-Sonare-Host-Down"
)

// Gate guards one upstream. Media gates stream unbuffered with a long timeout.
type Gate struct {
	key      atomic.Pointer[string]
	serving  atomic.Bool
	proxy    *httputil.ReverseProxy
	Requests atomic.Int64
	BytesOut atomic.Int64
}

// New returns a gate for upstream (e.g. http://127.0.0.1:18090). It starts released (503).
func New(upstream string, media bool) (*Gate, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	g := &Gate{}
	empty := ""
	g.key.Store(&empty)
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
	if media {
		transport.ResponseHeaderTimeout = time.Hour
	} else {
		transport.ResponseHeaderTimeout = 60 * time.Second
	}
	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.Out.Host = u.Host
			pr.Out.Header.Del(KeyHeader)
			pr.Out.Header.Del("X-Forwarded-For")
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set(HostDownHeader, "1")
			http.Error(w, "upstream down", http.StatusBadGateway)
		},
	}
	if media {
		g.proxy.FlushInterval = -1 // pass bytes on as they arrive
	}
	return g, nil
}

// SetKey sets the shared key. An empty key lets nothing through.
func (g *Gate) SetKey(k string) { g.key.Store(&k) }

// SetServing switches between forwarding and answering 503.
func (g *Gate) SetServing(on bool) { g.serving.Store(on) }

func (g *Gate) Serving() bool { return g.serving.Load() }

// Authorized says whether r carries the shared key.
func (g *Gate) Authorized(r *http.Request) bool {
	key := *g.key.Load()
	got := r.Header.Get(KeyHeader)
	return key != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.Authorized(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !g.serving.Load() {
		// The backend fails over at once on a 5xx carrying this header.
		w.Header().Set(HostDownHeader, "1")
		w.Header().Set("Retry-After", "5")
		http.Error(w, "this phone is not serving", http.StatusServiceUnavailable)
		return
	}
	g.Requests.Add(1)
	g.proxy.ServeHTTP(&countingWriter{ResponseWriter: w, n: &g.BytesOut}, r)
}

type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
