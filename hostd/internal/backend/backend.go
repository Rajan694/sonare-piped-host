// Package backend tells the Sonare backend which phone serves Piped: register (who I am and what
// role I think I have), claim (make me active) and release (I stopped). Requests are signed with
// PIPED_KEY. The wire format is the backend's, in sonare-backend/src/services/pipedHosts.ts.
package backend

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Register = "register"
	Claim    = "claim"
	Release  = "release"

	RoleActive   = "active"
	RoleStandby  = "standby"
	RoleReleased = "released"
)

// Request is the signed body. Only uuid, action, role, api_url and ts are signed.
type Request struct {
	UUID     string `json:"uuid"`
	Action   string `json:"action"`
	Role     string `json:"role"`
	APIURL   string `json:"api_url"`
	TS       int64  `json:"ts"`
	Name     string `json:"name"`
	Priority int    `json:"priority,omitempty"`
	Version  string `json:"version,omitempty"`
	Network  string `json:"network"`
	Metered  bool   `json:"metered"`
	Mode     string `json:"mode"`
}

type Host struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	APIURL string `json:"api_url"`
}

// Reply is what the backend answers on 200.
type Reply struct {
	OK     bool   `json:"ok"`
	You    string `json:"you"` // active, standby, released, superseded, unknown
	Epoch  int64  `json:"epoch"`
	Active *Host  `json:"active"`
}

// Error is a non-200 answer with the backend's error code.
type Error struct {
	Status int
	Code   string
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("backend %d %s: %s", e.Status, e.Code, e.Msg) }

// Sign is lowercase hex HMAC-SHA256(key, "uuid|action|role|api_url|ts").
func Sign(key string, r Request) string {
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "%s|%s|%s|%s|%d", r.UUID, r.Action, r.Role, r.APIURL, r.TS)
	return hex.EncodeToString(mac.Sum(nil))
}

type Client struct {
	BaseURL string // https://api.sonare.vip
	Key     string
	HTTP    *http.Client
	Now     func() time.Time

	mu     sync.Mutex
	lastTS int64
}

// nextTS is unix milliseconds, strictly increasing so a quick retry is never a replay.
func (c *Client) nextTS() int64 {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ts := now().UnixMilli()
	if ts <= c.lastTS {
		ts = c.lastTS + 1
	}
	c.lastTS = ts
	return ts
}

// Send signs and posts one request, retrying through Render's cold start (5xx, network errors)
// and rate limits for up to about two minutes. Each attempt gets a fresh ts and signature.
func (c *Client) Send(ctx context.Context, r Request) (*Reply, error) {
	delay := 3 * time.Second
	deadline := time.Now().Add(2 * time.Minute)
	for {
		rep, err, retry := c.once(ctx, r)
		if err == nil || !retry || time.Now().Add(delay).After(deadline) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		if delay < 30*time.Second {
			delay *= 2
		}
	}
}

func (c *Client) once(ctx context.Context, r Request) (*Reply, error, bool) {
	r.TS = c.nextTS()
	body, _ := json.Marshal(r)
	url := strings.TrimSuffix(c.BaseURL, "/") + "/api/v1/piped-hosts/" + r.Action
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sonare-hostd/"+r.Version)
	req.Header.Set("X-Sonare-Signature", Sign(c.Key, r))
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 70 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err, true
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 200 {
		var rep Reply
		if err := json.Unmarshal(raw, &rep); err != nil {
			return nil, fmt.Errorf("backend reply: %w", err), false
		}
		return &rep, nil, false
	}
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(raw, &e)
	be := &Error{Status: resp.StatusCode, Code: e.Error.Code, Msg: e.Error.Message}
	if be.Msg == "" {
		be.Msg = strings.TrimSpace(string(raw))
	}
	switch {
	case resp.StatusCode >= 500, resp.StatusCode == 429:
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && s < 60 {
			time.Sleep(time.Duration(s) * time.Second)
		}
		return nil, be, true
	case be.Code == "REPLAYED":
		return nil, be, true // a fresh ts fixes it
	}
	return nil, be, false
}

// Do sends action, and for claim/release from a device the backend doesn't know (a reset
// registry), registers first and repeats.
func (c *Client) Do(ctx context.Context, r Request) (*Reply, error) {
	rep, err := c.Send(ctx, r)
	if err != nil || rep.You != "unknown" || r.Action == Register {
		return rep, err
	}
	reg := r
	reg.Action = Register
	if r.Action == Claim {
		reg.Role = RoleReleased
	}
	if _, err := c.Send(ctx, reg); err != nil {
		return nil, err
	}
	return c.Send(ctx, r)
}

var ErrNoKey = errors.New("no Piped key")
