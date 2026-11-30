// Package reach checks this phone's Funnel address from the outside, the way the backend reaches
// it: it looks the public name up in public DNS and sends GET /_sonare/ping through each Funnel
// relay address it gets back.
//
// The phone's own checks (package check) talk to Piped on 127.0.0.1, so they pass even when the
// internet can't get to the phone. That is what the admin page sees then, and what these probes
// show on the phone too. Probing every minute or two also keeps the tunnels between the relays
// and this phone in use: Tailscale drops a peer that has been idle for a few minutes, and on a
// phone, building the tunnel again took minutes at a time (2026-11-30), so Render's first
// requests after a quiet spell all timed out.
package reach

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"
)

// PingPath is answered by sonare-hostd itself (204), behind the same key as Piped.
const PingPath = "/_sonare/ping"

// KeyHeader carries PIPED_KEY, as the backend sends it.
const KeyHeader = "X-Sonare-Key"

// Relay is one Funnel relay address and how the probe through it went.
type Relay struct {
	IP     string `json:"ip"`
	OK     bool   `json:"ok"`
	Millis int64  `json:"ms"`
	Error  string `json:"error,omitempty"`
}

// Result is one round of probes. OK means every relay got through; a relay that can't is one the
// backend may be sent to, so it counts.
type Result struct {
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	Relays []Relay   `json:"relays"`
	Error  string    `json:"error,omitempty"` // no relay could be tried (the name didn't resolve)
}

// Reached counts the relays that got through.
func (r Result) Reached() int {
	n := 0
	for _, x := range r.Relays {
		if x.OK {
			n++
		}
	}
	return n
}

// Summary is one line for logs and the CLI.
func (r Result) Summary() string {
	if r.Error != "" {
		return "not reachable from the internet: " + r.Error
	}
	if r.OK {
		return fmt.Sprintf("reachable from the internet through %d of %d Funnel relays", len(r.Relays), len(r.Relays))
	}
	s := fmt.Sprintf("reachable through %d of %d Funnel relays", r.Reached(), len(r.Relays))
	if r.Reached() == 0 {
		s = "not reachable from the internet"
	}
	for _, x := range r.Relays {
		if !x.OK {
			s += fmt.Sprintf("; %s: %s", x.IP, x.Error)
		}
	}
	return s
}

// Prober sends the probes. Each relay gets its own client, kept alive between rounds, so a round
// costs a few hundred bytes once connected rather than a TLS handshake.
type Prober struct {
	// LookupIP resolves the public name; nil uses net.DefaultResolver for IPv4 (Funnel relays
	// answer on IPv4, and phones on Wi-Fi often have no IPv6).
	LookupIP func(ctx context.Context, host string) ([]string, error)
	// Timeout per relay; zero means 15 s (a tunnel being rebuilt can take several seconds).
	Timeout time.Duration
	// TLS for tests (their own CA); nil uses the system's roots.
	TLS *tls.Config

	mu      sync.Mutex
	clients map[string]*http.Client
}

func (p *Prober) lookup(ctx context.Context, host string) ([]string, error) {
	if p.LookupIP != nil {
		return p.LookupIP(ctx, host)
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out, nil
}

func (p *Prober) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return 15 * time.Second
}

// client returns the kept-alive client that dials ip for every request, whatever the URL's host
// resolves to; TLS still checks the certificate against the URL's name.
func (p *Prober) client(ip string) *http.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.clients == nil {
		p.clients = map[string]*http.Client{}
	}
	if c, ok := p.clients[ip]; ok {
		return c
	}
	dialer := &net.Dialer{Timeout: p.timeout(), KeepAlive: -1} // the probes are the keepalive
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		},
		TLSClientConfig:     p.TLS.Clone(),
		TLSHandshakeTimeout: p.timeout(),
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     10 * time.Minute,
		ForceAttemptHTTP2:   false,
	}
	c := &http.Client{Transport: tr, Timeout: p.timeout()}
	p.clients[ip] = c
	return c
}

// forget drops clients for relays no longer in DNS, closing their connections.
func (p *Prober) forget(keep []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	want := map[string]bool{}
	for _, ip := range keep {
		want[ip] = true
	}
	for ip, c := range p.clients {
		if !want[ip] {
			c.CloseIdleConnections()
			delete(p.clients, ip)
		}
	}
}

// Probe pings publicURL (https://<name>) through every relay address of its name, all at once.
func (p *Prober) Probe(ctx context.Context, publicURL, key string) Result {
	res := Result{At: time.Now()}
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		res.Error = "no public address yet"
		return res
	}
	lookupCtx, cancel := context.WithTimeout(ctx, p.timeout())
	ips, err := p.lookup(lookupCtx, u.Hostname())
	cancel()
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = errors.New("no addresses")
		}
		res.Error = fmt.Sprintf("%s doesn't resolve: %v", u.Hostname(), err)
		return res
	}
	sort.Strings(ips)
	p.forget(ips)

	res.Relays = make([]Relay, len(ips))
	var wg sync.WaitGroup
	for i, ip := range ips {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res.Relays[i] = p.one(ctx, ip, publicURL+PingPath, key)
		}()
	}
	wg.Wait()
	res.OK = res.Reached() == len(res.Relays)
	return res
}

func (p *Prober) one(ctx context.Context, ip, target, key string) Relay {
	r := Relay{IP: ip}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	req.Header.Set(KeyHeader, key)
	req.Header.Set("User-Agent", "sonare-hostd reach")
	resp, err := p.client(ip).Do(req)
	r.Millis = time.Since(started).Milliseconds()
	if err != nil {
		r.Error = describe(err)
		return r
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNoContent:
		r.OK = true
	case resp.StatusCode == http.StatusForbidden:
		r.Error = "HTTP 403: the key was refused"
	case resp.StatusCode == http.StatusNotFound:
		r.Error = "HTTP 404: something else answers on this address"
	default:
		r.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return r
}

// describe shortens a timeout, the usual failure while a tunnel is being rebuilt.
func describe(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "no answer in time"
	}
	return err.Error()
}
