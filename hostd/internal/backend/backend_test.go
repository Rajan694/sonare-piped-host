package backend

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The backend's own test vector (sonare-backend BE-PHOST-001).
func TestSignMatchesBackend(t *testing.T) {
	got := Sign("test-key", Request{
		UUID: "11111111-1111-4111-8111-111111111111", Action: "claim", Role: "active",
		APIURL: "https://sonare-host-rmx1992.tailb61775.ts.net", TS: 1795879141685,
	})
	if want := "4e8c7395729aa508ebba02b44efde3893f29d7a592cd3838759d6f46b37e98ea"; got != want {
		t.Fatalf("signature %s, want %s", got, want)
	}
}

func TestClaimRegistersFirstWhenUnknown(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		json.NewDecoder(r.Body).Decode(&req)
		if Sign("k", req) != r.Header.Get("X-Sonare-Signature") {
			t.Errorf("bad signature on %s", req.Action)
		}
		calls = append(calls, req.Action+":"+req.Role)
		known := len(calls) > 1
		switch {
		case req.Action == Claim && !known:
			json.NewEncoder(w).Encode(Reply{OK: false, You: "unknown"})
		case req.Action == Register:
			json.NewEncoder(w).Encode(Reply{OK: true, You: req.Role})
		default:
			json.NewEncoder(w).Encode(Reply{OK: true, You: "active", Epoch: 7})
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Key: "k"}
	rep, err := c.Do(context.Background(), Request{UUID: "u", Action: Claim, Role: RoleActive, APIURL: "https://x", Name: "n"})
	if err != nil || rep.You != "active" || rep.Epoch != 7 {
		t.Fatalf("%+v %v", rep, err)
	}
	if len(calls) != 3 || calls[0] != "claim:active" || calls[1] != "register:released" || calls[2] != "claim:active" {
		t.Fatalf("calls %v", calls)
	}
}

func TestRetriesColdStartWithFreshTS(t *testing.T) {
	var n atomic.Int32
	var seen []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req.TS)
		if n.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		json.NewEncoder(w).Encode(Reply{OK: true, You: "released"})
	}))
	defer srv.Close()
	fixed := time.UnixMilli(1_000_000)
	c := &Client{BaseURL: srv.URL, Key: "k", Now: func() time.Time { return fixed }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rep, err := c.Send(ctx, Request{UUID: "u", Action: Release, Role: RoleReleased})
	if err != nil || rep.You != "released" {
		t.Fatalf("%+v %v", rep, err)
	}
	if len(seen) != 2 || seen[1] <= seen[0] {
		t.Fatalf("ts must increase between attempts: %v", seen)
	}
}

func TestBadSignatureIsNotRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(401)
		w.Write([]byte(`{"error":{"code":"BAD_SIGNATURE","message":"nope"}}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Key: "k"}
	_, err := c.Send(context.Background(), Request{UUID: "u", Action: Register, Role: RoleReleased})
	be, ok := err.(*Error)
	if !ok || be.Code != "BAD_SIGNATURE" || n.Load() != 1 {
		t.Fatalf("%v (calls %d)", err, n.Load())
	}
}
