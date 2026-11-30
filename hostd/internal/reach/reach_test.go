package reach

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// relay is a TLS server for "example.com" (httptest's certificate covers it) on 127.0.0.1; the
// probe reaches it by dialing the relay IP the lookup returns, whatever the name resolves to.
func relay(t *testing.T, h http.HandlerFunc) (*httptest.Server, *tls.Config) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	// On every loopback address, so 127.0.0.2 works as a second relay.
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener.Close()
	srv.Listener = ln
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, &tls.Config{RootCAs: pool}
}

func port(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	_, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbeReachesEveryRelay(t *testing.T) {
	var keys, conns atomic.Int32
	srv, cfg := relay(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PingPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get(KeyHeader) == "k" {
			keys.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	p := &Prober{
		TLS: cfg,
		// Two relay addresses that both lead to the test server.
		LookupIP: func(context.Context, string) ([]string, error) { return []string{"127.0.0.1", "127.0.0.2"}, nil },
	}
	url := "https://example.com:" + port(t, srv)

	for round := 0; round < 3; round++ {
		res := p.Probe(context.Background(), url, "k")
		if !res.OK || res.Reached() != 2 || res.Error != "" {
			t.Fatalf("round %d: %+v", round, res)
		}
	}
	if keys.Load() != 6 {
		t.Fatalf("the key went with %d of 6 pings", keys.Load())
	}
	// Kept alive: one connection per relay, not one per ping.
	if conns.Load() != 2 {
		t.Fatalf("%d connections for 6 pings through 2 relays", conns.Load())
	}
	if !strings.Contains(p.Probe(context.Background(), url, "k").Summary(), "2 of 2") {
		t.Fatal("summary should count the relays")
	}
}

func TestProbeReportsEachRelay(t *testing.T) {
	srv, cfg := relay(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(KeyHeader) != "right" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	p := &Prober{TLS: cfg, Timeout: 2 * time.Second,
		LookupIP: func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }}
	url := "https://example.com:" + port(t, srv)

	res := p.Probe(context.Background(), url, "wrong")
	if res.OK || res.Relays[0].OK || !strings.Contains(res.Relays[0].Error, "403") {
		t.Fatalf("a refused key should fail the relay: %+v", res)
	}
	if !strings.Contains(res.Summary(), "not reachable") {
		t.Fatalf("summary: %s", res.Summary())
	}
}

func TestProbeTimesOutOnASilentRelay(t *testing.T) {
	// Accepts TCP but never answers TLS, like a relay whose tunnel to the phone is down.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	_, p0, _ := net.SplitHostPort(ln.Addr().String())
	p := &Prober{Timeout: 300 * time.Millisecond,
		LookupIP: func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }}
	res := p.Probe(context.Background(), "https://example.com:"+p0, "k")
	if res.OK || res.Relays[0].Error != "no answer in time" {
		t.Fatalf("%+v", res)
	}
}

func TestProbeWithoutDNS(t *testing.T) {
	p := &Prober{LookupIP: func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }}
	res := p.Probe(context.Background(), "https://sonare-host-x.example.ts.net", "k")
	if res.OK || len(res.Relays) != 0 || !strings.Contains(res.Error, "doesn't resolve") {
		t.Fatalf("%+v", res)
	}
	if res := p.Probe(context.Background(), "", "k"); res.Error == "" {
		t.Fatal("no public address should be an error")
	}
}
