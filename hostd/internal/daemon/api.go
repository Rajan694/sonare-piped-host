package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Rajan694/sonare-piped-host/hostd/internal/backend"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/config"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/reach"
	"github.com/Rajan694/sonare-piped-host/hostd/web"
)

const tokenCookie = "sonare_host_token"

// LocalHandler serves the dashboard and API on 127.0.0.1. Callers prove they're the app or the
// Termux user with the token from the state dir: an Authorization: Bearer header, or ?token= once
// (which sets a cookie, for the WebView).
func (d *Daemon) LocalHandler(token string) http.Handler {
	mux := d.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("token"); q != "" && equal(q, token) {
			http.SetCookie(w, &http.Cookie{Name: tokenCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
			return
		}
		got := ""
		if h := r.Header.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
			got = h[7:]
		} else if c, err := r.Cookie(tokenCookie); err == nil {
			got = c.Value
		}
		if !equal(got, token) {
			http.Error(w, "open the dashboard from the app or `sonare-host open` (it carries the token)", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// TailnetHandler serves the same API to other machines on the tailnet, but only to ones signed
// in as the same Tailscale user as this phone.
func (d *Daemon) TailnetHandler() http.Handler {
	mux := d.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		login, same, err := d.Node.WhoIs(ctx, r.RemoteAddr)
		if err != nil || !same {
			d.logf("refused tailnet request from %s (%s)", r.RemoteAddr, login)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// FunnelAPIHandler is what Funnel :443 serves. /_sonare/* is the backend's control API for the
// admin page (docs/CONTROL-API.md), checked with the same X-Sonare-Key as Piped and answered by
// sonare-hostd itself, so it works while released. Everything else goes through the gate to Piped.
func (d *Daemon) FunnelAPIHandler() http.Handler {
	ctl := http.NewServeMux()
	ctl.HandleFunc("GET /_sonare/status", d.handleStatus)
	// This phone's own reachability probe (package reach): no work, just proof the path is up.
	ctl.HandleFunc("GET "+reach.PingPath, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	ctl.HandleFunc("POST /_sonare/connect", d.handleConnect)
	ctl.HandleFunc("POST /_sonare/disconnect", d.handleDisconnect)
	ctl.HandleFunc("POST /_sonare/check", d.handleCheck)
	ctl.HandleFunc("POST /_sonare/update", d.handleUpdate)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/_sonare/") {
			d.APIGate.ServeHTTP(w, r)
			return
		}
		if !d.APIGate.Authorized(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			d.logf("admin: %s from the backend", strings.TrimPrefix(r.URL.Path, "/_sonare/"))
		}
		ctl.ServeHTTP(w, r)
	})
}

func equal(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (d *Daemon) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /", web.Handler())
	mux.HandleFunc("GET /api/status", d.handleStatus)
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if name == "" {
			name = LogHostd
		}
		ring, ok := d.Logs[name]
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no log called " + name})
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n <= 0 {
			n = 200
		}
		writeJSON(w, 200, ring.Tail(n))
	})
	mux.HandleFunc("POST /api/connect", d.handleConnect)
	mux.HandleFunc("POST /api/disconnect", d.handleDisconnect)
	mux.HandleFunc("POST /api/check", d.handleCheck)
	mux.HandleFunc("POST /api/update", d.handleUpdate)
	mux.HandleFunc("POST /api/setup", d.handleSetup)
	return mux
}

func (d *Daemon) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, d.Status())
}

// Long operations run in the background; callers follow them through the status.
func (d *Daemon) handleConnect(w http.ResponseWriter, r *http.Request) {
	go func() {
		if err := d.Connect(context.Background()); err != nil {
			d.logf("connect failed: %v", err)
		}
	}()
	writeJSON(w, 202, map[string]string{"status": "connecting"})
}

func (d *Daemon) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := d.Disconnect(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "stopped"})
}

func (d *Daemon) handleCheck(w http.ResponseWriter, r *http.Request) {
	res, err := d.Check(r.Context())
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, res)
}

func (d *Daemon) handleUpdate(w http.ResponseWriter, r *http.Request) {
	go func() {
		if err := d.Update(context.Background()); err != nil {
			d.logf("update failed: %v", err)
		}
	}()
	writeJSON(w, 202, map[string]string{"status": "updating"})
}

// handleSetup changes the key, mode or priority from the dashboard. The name is fixed after
// setup: it is this phone's Tailscale name and Funnel address.
func (d *Daemon) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key      *string `json:"key"`
		Mode     *string `json:"mode"`
		Priority *int    `json:"priority"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "send JSON: {key?, mode?, priority?}"})
		return
	}
	d.opMu.Lock()
	defer d.opMu.Unlock()
	h := *d.Host
	if req.Key != nil {
		h.PipedKey = strings.ToLower(strings.TrimSpace(*req.Key))
	}
	if req.Mode != nil {
		h.Mode = *req.Mode
	}
	if req.Priority != nil {
		h.Priority = *req.Priority
	}
	if err := config.SaveHost(d.Paths, &h); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	modeChanged := h.Mode != d.Host.Mode
	*d.Host = h
	d.APIGate.SetKey(h.PipedKey)
	d.MediaGate.SetKey(h.PipedKey)
	d.logf("settings changed (key set: %v, mode %s, priority %d)", h.PipedKey != "", h.Mode, h.Priority)
	if d.APIGate.Serving() {
		action, role := backend.Register, d.currentRole()
		if modeChanged && h.Mode == config.ModeHandover {
			action = backend.Claim
		}
		go d.tellBackend(context.Background(), action, role)
	}
	writeJSON(w, 200, d.Status().Host)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
