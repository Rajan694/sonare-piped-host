package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Rajan694/sonare-piped-host/hostd/internal/config"
)

const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	paths := config.NewPaths(t.TempDir())
	host := &config.Host{UUID: config.NewUUID(), Name: "Test Phone", PipedKey: key}
	if err := config.SaveHost(paths, host); err != nil {
		t.Fatal(err)
	}
	d, err := New("0.2.0-test", paths, host, Options{Proot: "/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func call(t *testing.T, h http.Handler, method, path, k string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	if k != "" {
		req.Header.Set("X-Sonare-Key", k)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestControlNeedsTheKey(t *testing.T) {
	h := newTestDaemon(t).FunnelAPIHandler()
	if c := call(t, h, "GET", "/_sonare/status", "").Code; c != 403 {
		t.Fatalf("no key: %d", c)
	}
	if c := call(t, h, "GET", "/_sonare/status", strings.Repeat("f", 64)).Code; c != 403 {
		t.Fatalf("wrong key: %d", c)
	}
	rec := call(t, h, "GET", "/_sonare/status", key)
	if rec.Code != 200 {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	var s Status
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || s.Host.Name != "Test Phone" || s.Serving {
		t.Fatalf("%+v %v", s.Host, err)
	}
}

func TestControlWorksWhileReleasedButPipedDoesNot(t *testing.T) {
	h := newTestDaemon(t).FunnelAPIHandler()
	if c := call(t, h, "GET", "/streams/abc", key).Code; c != 503 {
		t.Fatalf("Piped path while released: %d, want 503 from the gate", c)
	}
	if c := call(t, h, "POST", "/_sonare/check", key).Code; c != 409 {
		t.Fatalf("check while not serving: %d, want 409", c)
	}
	if c := call(t, h, "POST", "/_sonare/status", key).Code; c != 405 {
		t.Fatalf("POST status: %d, want 405", c)
	}
	if c := call(t, h, "GET", "/_sonare/nope", key).Code; c != 404 {
		t.Fatalf("unknown control path: %d", c)
	}
}

func TestDisconnectFromControl(t *testing.T) {
	d := newTestDaemon(t)
	d.Host.BackendURL = "off"
	rec := call(t, d.FunnelAPIHandler(), "POST", "/_sonare/disconnect", key)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "stopped") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPingAnswersWithoutTouchingTheGate(t *testing.T) {
	d := newTestDaemon(t)
	h := d.FunnelAPIHandler()
	if c := call(t, h, "GET", "/_sonare/ping", "").Code; c != 403 {
		t.Fatalf("ping without the key: %d", c)
	}
	if c := call(t, h, "GET", "/_sonare/ping", key).Code; c != 204 {
		t.Fatalf("ping: %d, want 204 even while released", c)
	}
	if n := d.APIGate.Requests.Load(); n != 0 {
		t.Fatalf("pings counted as %d Piped requests", n)
	}
}
