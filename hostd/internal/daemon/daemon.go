// Package daemon ties sonare-hostd together: the Tailscale node and its Funnel gates, the parts
// under proot, health checks and updates. Connect and Disconnect are what the app's buttons do.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/Rajan694/sonare-piped-host/hostd/internal/backend"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/bundle"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/check"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/config"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/device"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/funnel"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/gate"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/logring"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/parts"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/reach"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/stack"
)

// Log names, as shown in the dashboard and `sonare-hostd logs <name>`.
const (
	LogHostd     = "hostd"
	LogTailscale = "tailscale"
)

type Phase string

const (
	PhaseIdle     Phase = "idle"     // not serving
	PhaseUpdating Phase = "updating" // downloading or unpacking parts
	PhaseStarting Phase = "starting" // starting parts / waiting for checks
	PhaseServing  Phase = "serving"
	PhaseStopping Phase = "stopping"
)

type Daemon struct {
	Version string
	Paths   config.Paths
	Host    *config.Host

	Store     *bundle.Store
	Stack     *stack.Stack
	Node      *funnel.Node
	APIGate   *gate.Gate
	MediaGate *gate.Gate
	Logs      map[string]*logring.Ring
	Device    *device.Monitor
	Reach     *reach.Prober

	startedAt time.Time

	opMu sync.Mutex // serialises connect/disconnect/update

	mu        sync.Mutex
	phase     Phase
	lastErr   string
	lastCheck *check.Result
	lastReach *reach.Result
	progress  map[string][2]int64
	manifest  string
	be        BackendInfo
}

// BackendInfo is the last exchange with the Sonare backend's host registry.
type BackendInfo struct {
	URL       string         `json:"url"`
	Action    string         `json:"action,omitempty"`
	At        time.Time      `json:"at,omitempty"`
	Reply     *backend.Reply `json:"reply,omitempty"`
	LastError string         `json:"lastError,omitempty"`
}

// Options are how the host was started (Termux or the app).
type Options struct {
	Proot       string   // proot binary; empty = from PATH
	ProotEnv    []string // extra environment for proot
	BindLocalBG bool
	JavaMaxHeap string
}

func New(version string, paths config.Paths, host *config.Host, opt Options) (*Daemon, error) {
	if err := paths.Ensure(); err != nil {
		return nil, err
	}
	d := &Daemon{Version: version, Paths: paths, Host: host, startedAt: time.Now(), phase: PhaseIdle,
		progress: map[string][2]int64{}, Logs: map[string]*logring.Ring{}}
	for _, name := range []string{LogHostd, LogTailscale, "bg-helper", "piped-proxy", "piped"} {
		d.Logs[name] = logring.New(500, filepath.Join(paths.Logs, name+".log"), 2<<20)
	}
	d.Store = &bundle.Store{
		Dir:    paths.Parts,
		Client: &http.Client{Timeout: 30 * time.Minute},
		Logf:   d.logf,
		Progress: func(part string, done, total int64) {
			d.mu.Lock()
			d.progress[part] = [2]int64{done, total}
			d.mu.Unlock()
		},
	}
	proot := opt.Proot
	if proot == "" {
		p, err := exec.LookPath("proot")
		if err != nil {
			return nil, errors.New("proot not found: in Termux run `pkg install proot`")
		}
		proot = p
	}
	env := parts.Env{
		Paths: paths, Store: d.Store, Proot: proot, ExtraEnv: opt.ProotEnv,
		PublicURL:   d.PublicURL,
		BindLocalBG: opt.BindLocalBG, JavaMaxHeap: opt.JavaMaxHeap,
	}
	d.Stack = stack.New(parts.Specs(env), d.Logs, d.logf)
	var err error
	if d.APIGate, err = gate.New("http://"+parts.PipedAddr, false); err != nil {
		return nil, err
	}
	if d.MediaGate, err = gate.New("http://"+parts.ProxyAddr, true); err != nil {
		return nil, err
	}
	d.APIGate.SetKey(host.PipedKey)
	d.MediaGate.SetKey(host.PipedKey)
	tsLog := d.Logs[LogTailscale]
	d.Device = &device.Monitor{
		StateFile: filepath.Join(paths.Root, "data-usage.json"),
		Served:    func() int64 { return d.APIGate.BytesOut.Load() + d.MediaGate.BytesOut.Load() },
		Logf:      d.logf,
		OnNetworkChange: func(device.Network) {
			// Tell the backend (it ranks unmetered phones first) and re-check over the new path.
			go d.tellBackend(context.Background(), backend.Register, d.currentRole())
			if d.Phase() == PhaseServing {
				go d.runCheck(context.Background())
			}
		},
	}
	d.Reach = &reach.Prober{}
	d.Node = &funnel.Node{
		Dir:      paths.Tsnet,
		Hostname: host.Hostname(),
		Logf:     func(f string, a ...any) { tsLog.Log(fmt.Sprintf(f, a...)) },
		UserLogf: func(f string, a ...any) { d.logf("tailscale: "+f, a...) },
	}
	return d, nil
}

func (d *Daemon) logf(format string, args ...any) {
	d.Logs[LogHostd].Log(fmt.Sprintf(format, args...))
}

func (d *Daemon) setPhase(p Phase, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.phase = p
	if err != nil {
		d.lastErr = err.Error()
	} else if p == PhaseServing || p == PhaseIdle {
		d.lastErr = ""
	}
}

// PublicURL is https://<this phone's Funnel name>, or "" before the node is running.
func (d *Daemon) PublicURL() string {
	if n := d.Node.Status().DNSName; n != "" {
		return "https://" + n
	}
	return ""
}

// Run starts the Tailscale node, then serves until ctx ends. If the phone was serving when it
// last stopped, it connects again by itself.
func (d *Daemon) Run(ctx context.Context) error {
	d.logf("sonare-hostd %s starting as %s", d.Version, d.Host.Hostname())
	if err := d.Node.Start(ctx); err != nil {
		return fmt.Errorf("tailscale: %w", err)
	}
	go func() {
		if err := d.Node.WaitRunning(ctx); err != nil {
			return
		}
		d.logf("tailscale is up as %s", d.Node.Status().DNSName)
		if err := d.Node.Serve(funnel.Handlers{API: d.FunnelAPIHandler(), Media: d.MediaGate, Tailnet: d.TailnetHandler()}); err != nil {
			d.logf("funnel: %v", err)
			d.setPhase(d.Phase(), err)
			return
		}
		d.logf("funnel is listening on %s (:443) and :8443", d.PublicURL())
		go d.reachLoop(ctx)
		if d.Host.AutoConnect {
			if err := d.Connect(ctx); err != nil {
				d.logf("reconnect after start failed: %v", err)
			}
		} else {
			d.tellBackend(ctx, backend.Register, backend.RoleReleased)
		}
	}()
	go d.checkLoop(ctx)
	go d.Device.Run(ctx)
	<-ctx.Done()
	d.logf("shutting down")
	d.APIGate.SetServing(false)
	d.MediaGate.SetServing(false)
	d.Stack.Stop()
	d.Node.Close()
	return nil
}

func (d *Daemon) Phase() Phase {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.phase
}

// Connect makes this phone serve: parts downloaded and running, checks passing, gates open.
func (d *Daemon) Connect(ctx context.Context) error {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	if d.Host.PipedKey == "" {
		return errors.New("no Piped key yet: set it with `sonare-hostd setup --key ...`")
	}
	if !d.Store.Ready() {
		if err := d.updateLocked(ctx); err != nil {
			return err
		}
	}
	d.setPhase(PhaseStarting, nil)
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err := d.Node.WaitRunning(waitCtx)
	cancel()
	if err != nil {
		err = errors.New("tailscale isn't running yet: sign this phone in with the link on the dashboard")
		d.setPhase(PhaseIdle, err)
		return err
	}
	certCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	if err := d.Node.PrefetchCert(certCtx); err != nil {
		d.logf("HTTPS certificate not ready yet: %v (continuing; Funnel fetches it on first use)", err)
	}
	cancel()
	d.logf("starting parts")
	if err := d.Stack.Start(ctx); err != nil {
		d.setPhase(PhaseIdle, err)
		return err
	}
	res := d.runCheck(ctx)
	if !res.OK {
		d.logf("checks failed; serving anyway so you can see what's wrong (the backend skips unhealthy hosts)")
	}
	d.APIGate.SetServing(true)
	d.MediaGate.SetServing(true)
	d.setPhase(PhaseServing, nil)
	d.logf("serving at %s", d.PublicURL())
	if d.Host.Mode == config.ModeStandby {
		go d.tellBackend(context.Background(), backend.Register, backend.RoleStandby)
	} else {
		go d.tellBackend(context.Background(), backend.Claim, backend.RoleActive)
	}
	return d.saveAutoConnect(true)
}

// Disconnect stops serving: gates answer 503 (the Funnel address stays up) and parts stop.
func (d *Daemon) Disconnect() error {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	d.setPhase(PhaseStopping, nil)
	d.APIGate.SetServing(false)
	d.MediaGate.SetServing(false)
	d.Stack.Stop()
	d.setPhase(PhaseIdle, nil)
	d.logf("stopped serving")
	go d.tellBackend(context.Background(), backend.Release, backend.RoleReleased)
	return d.saveAutoConnect(false)
}

// currentRole is what this phone should tell the backend it is when nothing changed but its
// details (network, version).
func (d *Daemon) currentRole() string {
	switch {
	case !d.APIGate.Serving():
		return backend.RoleReleased
	case d.Host.Mode == config.ModeStandby:
		return backend.RoleStandby
	}
	return backend.RoleActive
}

// tellBackend reports this phone's role to the Sonare backend. Failures are logged, never fatal:
// the backend also falls back to other phones and the PC on its own.
func (d *Daemon) tellBackend(ctx context.Context, action, role string) {
	if d.Host.BackendURL == "" || d.Host.BackendURL == "off" || d.Host.PipedKey == "" {
		return
	}
	apiURL := d.PublicURL()
	if apiURL == "" {
		return
	}
	name := d.Host.Name
	if len(name) > 63 {
		name = name[:63]
	}
	nw := d.Device.Info().Network
	if nw.Type == "" {
		nw.Type = "unknown"
	}
	c := &backend.Client{BaseURL: d.Host.BackendURL, Key: d.Host.PipedKey}
	rep, err := c.Do(ctx, backend.Request{
		UUID: d.Host.UUID, Action: action, Role: role, APIURL: apiURL,
		Name: name, Priority: d.Host.Priority, Version: d.Version,
		Network: nw.Type, Metered: nw.Metered, Mode: d.Host.Mode,
	})
	d.mu.Lock()
	d.be = BackendInfo{URL: d.Host.BackendURL, Action: action, At: time.Now(), Reply: rep}
	if err != nil {
		d.be.LastError = err.Error()
	}
	d.mu.Unlock()
	if err != nil {
		d.logf("backend %s failed: %v", action, err)
		return
	}
	active := "none"
	if rep.Active != nil {
		active = rep.Active.Name
	}
	d.logf("backend %s: this phone is %s (epoch %d, active: %s)", action, rep.You, rep.Epoch, active)
	if rep.You == "superseded" && d.APIGate.Serving() {
		d.logf("another phone is active now; this one stops serving")
		go d.Disconnect()
	}
}

func (d *Daemon) saveAutoConnect(on bool) error {
	if d.Host.AutoConnect == on {
		return nil
	}
	d.Host.AutoConnect = on
	return config.SaveHost(d.Paths, d.Host)
}

// Update downloads changed parts and, if serving, restarts them.
func (d *Daemon) Update(ctx context.Context) error {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	return d.updateLocked(ctx)
}

func (d *Daemon) updateLocked(ctx context.Context) error {
	prev := d.Phase()
	d.setPhase(PhaseUpdating, nil)
	m, err := d.Store.FetchManifest(ctx, d.Host.ManifestURL)
	if err != nil {
		d.setPhase(prev, err)
		return err
	}
	if newerThan(m.MinHostd, d.Version) {
		err := fmt.Errorf("these parts need sonare-hostd %s or newer (this is %s); update sonare-hostd first", m.MinHostd, d.Version)
		d.setPhase(prev, err)
		return err
	}
	changed, err := d.Store.Update(ctx, d.Host.ManifestURL, m)
	d.mu.Lock()
	d.progress = map[string][2]int64{}
	d.manifest = m.Version
	d.mu.Unlock()
	if err != nil {
		d.setPhase(prev, err)
		return err
	}
	d.logf("parts are at %s (changed: %v)", m.Version, changed)
	if len(changed) > 0 && d.Stack.Running() {
		d.logf("restarting parts on the new version")
		d.Stack.Stop()
		if err := d.Stack.Start(ctx); err != nil {
			d.setPhase(PhaseIdle, err)
			d.APIGate.SetServing(false)
			d.MediaGate.SetServing(false)
			return err
		}
	}
	d.setPhase(prev, nil)
	return nil
}

func (d *Daemon) runCheck(ctx context.Context) check.Result {
	c := check.Checker{Base: "http://" + parts.PipedAddr, ProxyBase: "http://" + parts.ProxyAddr}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	res := c.Run(cctx)
	d.mu.Lock()
	d.lastCheck = &res
	d.mu.Unlock()
	for _, s := range res.Steps {
		mark := "ok  "
		if !s.OK {
			mark = "FAIL"
		}
		d.logf("check %s %-8s %s (%d ms)", mark, s.Name, s.Detail, s.Millis)
	}
	return res
}

// How often to ping this phone's own Funnel address through each relay: often enough that
// Tailscale never drops the tunnels as idle (it trims peers after about five minutes), less
// often on a metered network. Variables so the tests can shorten them.
var (
	reachEvery        = 90 * time.Second
	reachEveryMetered = 4 * time.Minute
)

// reachLoop probes the public address until ctx ends, whether or not the phone is serving: the
// admin page's buttons need the address too. It logs when the answer changes.
func (d *Daemon) reachLoop(ctx context.Context) {
	var prev *reach.Result
	for {
		res := d.Reach.Probe(ctx, d.PublicURL(), d.Host.PipedKey)
		if ctx.Err() != nil {
			return
		}
		d.mu.Lock()
		d.lastReach = &res
		d.mu.Unlock()
		if prev == nil || prev.OK != res.OK || prev.Reached() != res.Reached() || (prev.Error == "") != (res.Error == "") {
			d.logf("%s", res.Summary())
		}
		prev = &res
		every := reachEvery
		if d.Device.Info().Network.Metered {
			every = reachEveryMetered
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Check runs the Piped checks now (only while the parts run).
func (d *Daemon) Check(ctx context.Context) (check.Result, error) {
	if !d.Stack.Running() {
		return check.Result{}, errors.New("not serving")
	}
	return d.runCheck(ctx), nil
}

func (d *Daemon) checkLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if d.Phase() == PhaseServing {
				d.runCheck(ctx)
			}
		}
	}
}

// newerThan compares dotted versions ("0.2.0" > "0.1.9"); unparsable versions never block.
func newerThan(a, b string) bool {
	var x, y [3]int
	if _, err := fmt.Sscanf(a, "%d.%d.%d", &x[0], &x[1], &x[2]); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(b, "%d.%d.%d", &y[0], &y[1], &y[2]); err != nil {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// Status is everything the dashboard shows.
type Status struct {
	Version   string              `json:"version"`
	Host      HostInfo            `json:"host"`
	Phase     Phase               `json:"phase"`
	Serving   bool                `json:"serving"`
	LastError string              `json:"lastError,omitempty"`
	PublicURL string              `json:"publicUrl,omitempty"`
	Tailscale funnel.Status       `json:"tailscale"`
	Gates     map[string]GateInfo `json:"gates"`
	Parts     []stack.PartStatus  `json:"parts"`
	Bundle    BundleInfo          `json:"bundle"`
	Check     *check.Result       `json:"check,omitempty"`
	Reach     *reach.Result       `json:"reach,omitempty"` // this phone's address, tried from the internet
	Progress  map[string][2]int64 `json:"progress,omitempty"`
	StartedAt time.Time           `json:"startedAt"`
	Process   ProcessInfo         `json:"process"`
	Backend   BackendInfo         `json:"backend"`
	Device    device.Info         `json:"device"`
}

type HostInfo struct {
	UUID     string `json:"uuid"`
	Name     string `json:"name"`
	Hostname string `json:"hostname"`
	Mode     string `json:"mode"`
	Priority int    `json:"priority"`
	KeySet   bool   `json:"keySet"`
}

type GateInfo struct {
	Serving  bool  `json:"serving"`
	Requests int64 `json:"requests"`
	BytesOut int64 `json:"bytesOut"`
}

type BundleInfo struct {
	Ready   bool              `json:"ready"`
	Version string            `json:"version,omitempty"`
	Sources map[string]string `json:"sources,omitempty"`
}

type ProcessInfo struct {
	PID int `json:"pid"`
}

func (d *Daemon) Status() Status {
	d.mu.Lock()
	s := Status{
		Version: d.Version, Phase: d.phase, LastError: d.lastErr, Check: d.lastCheck, Reach: d.lastReach,
		StartedAt: d.startedAt, Process: ProcessInfo{PID: os.Getpid()}, Backend: d.be,
		Device: d.Device.Info(),
	}
	if len(d.progress) > 0 {
		s.Progress = map[string][2]int64{}
		for k, v := range d.progress {
			s.Progress[k] = v
		}
	}
	d.mu.Unlock()
	s.Host = HostInfo{UUID: d.Host.UUID, Name: d.Host.Name, Hostname: d.Host.Hostname(),
		Mode: d.Host.Mode, Priority: d.Host.Priority, KeySet: d.Host.PipedKey != ""}
	s.Serving = d.APIGate.Serving()
	s.PublicURL = d.PublicURL()
	s.Tailscale = d.Node.Status()
	s.Gates = map[string]GateInfo{
		"api":   {d.APIGate.Serving(), d.APIGate.Requests.Load(), d.APIGate.BytesOut.Load()},
		"media": {d.MediaGate.Serving(), d.MediaGate.Requests.Load(), d.MediaGate.BytesOut.Load()},
	}
	s.Parts = d.Stack.Status()
	if st, err := d.Store.State(); err == nil {
		s.Bundle = BundleInfo{Ready: d.Store.Ready(), Version: st.Version, Sources: st.Sources}
	}
	return s
}
