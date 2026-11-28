package gate

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newGate(t *testing.T, upstream http.HandlerFunc) (*Gate, *httptest.Server) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	g, err := New(up.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	g.SetKey(testKey)
	g.SetServing(true)
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return g, srv
}

func do(t *testing.T, method, url, key string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if key != "" {
		req.Header.Set(KeyHeader, key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestKeyIsRequired(t *testing.T) {
	_, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	if c := do(t, "GET", srv.URL+"/healthcheck", "").StatusCode; c != 403 {
		t.Fatalf("no key: got %d, want 403", c)
	}
	if c := do(t, "GET", srv.URL+"/healthcheck", strings.Repeat("0", 64)).StatusCode; c != 403 {
		t.Fatalf("wrong key: got %d, want 403", c)
	}
	if c := do(t, "GET", srv.URL+"/healthcheck", testKey).StatusCode; c != 200 {
		t.Fatalf("right key: got %d, want 200", c)
	}
}

func TestEmptyConfiguredKeyLetsNothingThrough(t *testing.T) {
	g, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) {})
	g.SetKey("")
	if c := do(t, "GET", srv.URL+"/", "x").StatusCode; c != 403 {
		t.Fatalf("got %d, want 403", c)
	}
}

func TestOnlyGetAndHead(t *testing.T) {
	_, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) {})
	if c := do(t, "POST", srv.URL+"/", testKey).StatusCode; c != 403 {
		t.Fatalf("POST: got %d, want 403", c)
	}
	if c := do(t, "HEAD", srv.URL+"/", testKey).StatusCode; c != 200 {
		t.Fatalf("HEAD: got %d, want 200", c)
	}
}

func TestKeyIsNotForwarded(t *testing.T) {
	var seen string
	_, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) { seen = r.Header.Get(KeyHeader) })
	do(t, "GET", srv.URL+"/", testKey)
	if seen != "" {
		t.Fatalf("upstream saw the key %q", seen)
	}
}

func TestReleasedAnswers503(t *testing.T) {
	g, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) {})
	g.SetServing(false)
	resp := do(t, "GET", srv.URL+"/", testKey)
	if resp.StatusCode != 503 || resp.Header.Get(HostDownHeader) != "1" {
		t.Fatalf("got %d %q, want 503 with %s", resp.StatusCode, resp.Header.Get(HostDownHeader), HostDownHeader)
	}
	// Without the key it still says 403, so a released phone leaks nothing.
	if c := do(t, "GET", srv.URL+"/", "").StatusCode; c != 403 {
		t.Fatalf("no key while released: got %d, want 403", c)
	}
}

func TestDownUpstreamIsMarked(t *testing.T) {
	g, err := New("http://127.0.0.1:1", false) // nothing listens on port 1
	if err != nil {
		t.Fatal(err)
	}
	g.SetKey(testKey)
	g.SetServing(true)
	srv := httptest.NewServer(g)
	defer srv.Close()
	resp := do(t, "GET", srv.URL+"/", testKey)
	if resp.StatusCode != 502 || resp.Header.Get(HostDownHeader) != "1" {
		t.Fatalf("got %d %q, want 502 with %s", resp.StatusCode, resp.Header.Get(HostDownHeader), HostDownHeader)
	}
}

func TestUpstream502IsNotMarkedHostDown(t *testing.T) {
	// A 502 that Piped itself returns (e.g. YouTube trouble) must not make the backend fail over.
	_, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	resp := do(t, "GET", srv.URL+"/", testKey)
	if resp.StatusCode != 502 || resp.Header.Get(HostDownHeader) != "" {
		t.Fatalf("got %d %q, want a plain 502", resp.StatusCode, resp.Header.Get(HostDownHeader))
	}
}

func TestRangeAndBytesCounted(t *testing.T) {
	g, srv := newGate(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-3" {
			t.Errorf("range not passed: %q", r.Header.Get("Range"))
		}
		w.WriteHeader(206)
		io.WriteString(w, "abcd")
	})
	req, _ := http.NewRequest("GET", srv.URL+"/a", nil)
	req.Header.Set(KeyHeader, testKey)
	req.Header.Set("Range", "bytes=0-3")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || g.BytesOut.Load() != 4 || g.Requests.Load() != 1 {
		t.Fatalf("status %d bytes %d requests %d", resp.StatusCode, g.BytesOut.Load(), g.Requests.Load())
	}
}
