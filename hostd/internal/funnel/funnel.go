// Package funnel runs this phone's Tailscale node in-process (tsnet): no tailscaled, no root, no
// VPN slot. It publishes the two gates with Funnel (:443 API, :8443 media) and opens the control
// API on the tailnet (:8099) for other phones and the laptop.
package funnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

type Status struct {
	State   string   `json:"state"` // NoState, NeedsLogin, Starting, Running, Stopped, ...
	AuthURL string   `json:"authUrl,omitempty"`
	DNSName string   `json:"dnsName,omitempty"` // without the trailing dot
	IPs     []string `json:"ips,omitempty"`
	Serving bool     `json:"serving"` // Funnel listeners are up
	CertOK  bool     `json:"certOk"`  // the HTTPS certificate is in hand
	LastErr string   `json:"lastError,omitempty"`
}

type Handlers struct {
	API     http.Handler // Funnel :443 -> gate -> Piped
	Media   http.Handler // Funnel :8443 -> gate -> piped-proxy
	Tailnet http.Handler // tailnet :8099 -> control API (WhoIs-checked)
}

type Node struct {
	Dir      string
	Hostname string
	Logf     func(string, ...any) // tsnet's chatty log
	UserLogf func(string, ...any) // things worth showing

	mu      sync.Mutex
	srv     *tsnet.Server
	lc      *local.Client
	servers []*http.Server
	status  Status
}

func (n *Node) Status() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status
}

func (n *Node) setErr(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if err == nil {
		n.status.LastErr = ""
	} else {
		n.status.LastErr = err.Error()
	}
}

// Start brings the node up and keeps refreshing its status. It returns at once; until the phone
// is signed in, Status().AuthURL holds the link to sign it in.
func (n *Node) Start(ctx context.Context) error {
	n.mu.Lock()
	if n.srv != nil {
		n.mu.Unlock()
		return nil
	}
	srv := &tsnet.Server{
		Dir:      n.Dir,
		Hostname: n.Hostname,
		Logf:     func(f string, a ...any) { n.Logf(f, a...) },
		UserLogf: func(f string, a ...any) { n.UserLogf(f, a...) },
	}
	n.srv = srv
	n.mu.Unlock()
	if err := srv.Start(); err != nil {
		return err
	}
	lc, err := srv.LocalClient()
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.lc = lc
	n.mu.Unlock()
	go n.poll(ctx, srv)
	return nil
}

func (n *Node) poll(ctx context.Context, srv *tsnet.Server) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		n.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n.mu.Lock()
		same := n.srv == srv
		n.mu.Unlock()
		if !same {
			return
		}
	}
}

func (n *Node) refresh(ctx context.Context) {
	n.mu.Lock()
	lc := n.lc
	n.mu.Unlock()
	if lc == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := lc.StatusWithoutPeers(cctx)
	if err != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.status.State = st.BackendState
	n.status.AuthURL = st.AuthURL
	if st.Self != nil {
		n.status.DNSName = strings.TrimSuffix(st.Self.DNSName, ".")
		n.status.IPs = n.status.IPs[:0]
		for _, ip := range st.Self.TailscaleIPs {
			n.status.IPs = append(n.status.IPs, ip.String())
		}
	}
}

// WaitRunning blocks until the node is signed in and running.
func (n *Node) WaitRunning(ctx context.Context) error {
	for {
		n.refresh(ctx)
		if s := n.Status(); s.State == "Running" && s.DNSName != "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// PrefetchCert gets the HTTPS certificate now, so the first real request doesn't wait for it.
func (n *Node) PrefetchCert(ctx context.Context) error {
	n.mu.Lock()
	lc, name := n.lc, n.status.DNSName
	n.mu.Unlock()
	if lc == nil || name == "" {
		return errors.New("not running yet")
	}
	_, _, err := lc.CertPair(ctx, name)
	n.mu.Lock()
	n.status.CertOK = err == nil
	n.mu.Unlock()
	n.setErr(err)
	return err
}

// Serve opens the Funnel and tailnet listeners. Call it once the node is running.
func (n *Node) Serve(h Handlers) error {
	n.mu.Lock()
	srv := n.srv
	n.mu.Unlock()
	if srv == nil {
		return errors.New("node not started")
	}
	api, err := srv.ListenFunnel("tcp", ":443")
	if err != nil {
		n.setErr(err)
		return fmt.Errorf("funnel :443: %w (is Funnel allowed for this tailnet? see the Tailscale admin ACL nodeAttrs)", err)
	}
	media, err := srv.ListenFunnel("tcp", ":8443")
	if err != nil {
		api.Close()
		n.setErr(err)
		return fmt.Errorf("funnel :8443: %w", err)
	}
	ctl, err := srv.Listen("tcp", ":8099")
	if err != nil {
		api.Close()
		media.Close()
		return fmt.Errorf("tailnet :8099: %w", err)
	}
	servers := []*http.Server{
		{Handler: h.API, ReadHeaderTimeout: 20 * time.Second},
		{Handler: h.Media, ReadHeaderTimeout: 20 * time.Second},
		{Handler: h.Tailnet, ReadHeaderTimeout: 20 * time.Second},
	}
	for i, ln := range []net.Listener{api, media, ctl} {
		s := servers[i]
		go func() {
			if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				n.UserLogf("listener stopped: %v", err)
			}
		}()
	}
	n.mu.Lock()
	n.servers = servers
	n.status.Serving = true
	n.mu.Unlock()
	return nil
}

// Close shuts the node and its listeners down.
func (n *Node) Close() error {
	n.mu.Lock()
	srv, servers := n.srv, n.servers
	n.srv, n.lc, n.servers = nil, nil, nil
	n.status.Serving = false
	n.mu.Unlock()
	for _, s := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		s.Shutdown(ctx)
		cancel()
	}
	if srv != nil {
		return srv.Close()
	}
	return nil
}

// WhoIs says which tailnet user or tag is behind a tailnet connection.
func (n *Node) WhoIs(ctx context.Context, remoteAddr string) (login string, sameUser bool, err error) {
	n.mu.Lock()
	lc := n.lc
	n.mu.Unlock()
	if lc == nil {
		return "", false, errors.New("not running")
	}
	who, err := lc.WhoIs(ctx, remoteAddr)
	if err != nil {
		return "", false, err
	}
	self, err := lc.StatusWithoutPeers(ctx)
	if err != nil || self.Self == nil {
		return "", false, errors.New("no self status")
	}
	login = who.UserProfile.LoginName
	return login, who.Node.User == self.Self.UserID, nil
}

// Peers lists online tailnet machines whose name starts with prefix (other phone hosts).
func (n *Node) Peers(ctx context.Context, prefix string) ([]*ipnstate.PeerStatus, error) {
	n.mu.Lock()
	lc := n.lc
	n.mu.Unlock()
	if lc == nil {
		return nil, errors.New("not running")
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return nil, err
	}
	var out []*ipnstate.PeerStatus
	for _, p := range st.Peer {
		if strings.HasPrefix(p.HostName, prefix) || strings.HasPrefix(p.DNSName, prefix) {
			out = append(out, p)
		}
	}
	return out, nil
}

// HTTPClient talks to other tailnet machines (peer phones) through this node.
func (n *Node) HTTPClient() *http.Client {
	n.mu.Lock()
	srv := n.srv
	n.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.HTTPClient()
}
