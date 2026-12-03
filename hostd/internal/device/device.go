// Package device reports what the admin page wants to know about the phone itself: model,
// battery (through Termux:API's termux-battery-status), which network it's on, and how much
// data it has served through Funnel this month on Wi-Fi and on mobile data.
package device

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Battery struct {
	Level       int     `json:"level"`
	Temperature float64 `json:"temperature"`
	Charging    bool    `json:"charging"`
	Health      string  `json:"health,omitempty"`
}

type Network struct {
	Type    string `json:"type"` // wifi, mobile, unknown
	Metered bool   `json:"metered"`
}

type Data struct {
	Month       string `json:"month"` // 2026-11
	WifiBytes   int64  `json:"wifiBytes"`
	MobileBytes int64  `json:"mobileBytes"`
}

type Info struct {
	Model   string   `json:"model,omitempty"`
	Android string   `json:"android,omitempty"`
	Battery *Battery `json:"battery"`
	Network Network  `json:"network"`
	Data    Data     `json:"data"`
}

// Monitor refreshes Info every minute. OnNetworkChange runs when the phone moves between Wi-Fi
// and mobile data. Served() is the total bytes sent through Funnel so far (both gates).
type Monitor struct {
	StateFile       string
	Served          func() int64
	OnNetworkChange func(Network)
	Logf            func(string, ...any)

	mu       sync.Mutex
	info     Info
	lastSeen int64
}

func (m *Monitor) Info() Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info
}

func (m *Monitor) Run(ctx context.Context) {
	m.load()
	model, android := getprop("ro.product.model"), getprop("ro.build.version.release")
	m.mu.Lock()
	m.info.Model, m.info.Android = model, android
	m.lastSeen = m.Served()
	m.mu.Unlock()
	m.refresh(ctx)
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.save()
			return
		case <-t.C:
			m.refresh(ctx)
		}
	}
}

func (m *Monitor) refresh(ctx context.Context) {
	bat := battery(ctx)
	nw := currentNetwork()
	served := m.Served()

	m.mu.Lock()
	prevType := m.info.Network.Type
	month := time.Now().Format("2006-01")
	if m.info.Data.Month != month {
		m.info.Data = Data{Month: month}
	}
	delta := served - m.lastSeen
	if delta < 0 { // counters restarted with the daemon
		delta = served
	}
	m.lastSeen = served
	// Bytes since the last tick go to the network the phone was on then.
	switch prevType {
	case "mobile":
		m.info.Data.MobileBytes += delta
	default:
		m.info.Data.WifiBytes += delta
	}
	m.info.Battery = bat
	m.info.Network = nw
	m.mu.Unlock()
	m.save()

	if prevType != "" && prevType != nw.Type && m.OnNetworkChange != nil {
		m.Logf("network changed: %s -> %s", prevType, nw.Type)
		m.OnNetworkChange(nw)
	}
}

func (m *Monitor) load() {
	b, err := os.ReadFile(m.StateFile)
	if err != nil {
		return
	}
	var d Data
	if json.Unmarshal(b, &d) == nil {
		m.info.Data = d
	}
}

func (m *Monitor) save() {
	m.mu.Lock()
	b, _ := json.Marshal(m.info.Data)
	m.mu.Unlock()
	tmp := m.StateFile + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, m.StateFile)
	}
}

func getprop(name string) string {
	out, err := exec.Command("/system/bin/getprop", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// battery asks Termux:API. It returns nil when Termux:API isn't installed (the command then
// hangs, hence the timeout) or answers nonsense.
func battery(ctx context.Context) *Battery {
	path, err := lookPath("termux-battery-status")
	if err != nil {
		return sysfsBattery()
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, path).Output()
	if err != nil {
		return nil
	}
	var r struct {
		Health      string  `json:"health"`
		Percentage  int     `json:"percentage"`
		Plugged     string  `json:"plugged"`
		Status      string  `json:"status"`
		Temperature float64 `json:"temperature"`
	}
	if json.Unmarshal(out, &r) != nil {
		return nil
	}
	return &Battery{
		Level:       r.Percentage,
		Temperature: r.Temperature,
		Charging:    r.Status == "CHARGING" || r.Status == "FULL" || (r.Plugged != "" && r.Plugged != "UNPLUGGED"),
		Health:      r.Health,
	}
}

// sysfsBattery reads the kernel's battery files, for phones without Termux:API (it needs
// Android 7, so Android 6 hosts go without it). Newer Androids hide these from apps; then nil.
func sysfsBattery() *Battery {
	dir := "/sys/class/power_supply/battery"
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	level, err := strconv.Atoi(read("capacity"))
	if err != nil {
		return nil
	}
	b := &Battery{Level: level, Health: strings.ToUpper(read("health"))}
	status := strings.ToUpper(read("status"))
	b.Charging = status == "CHARGING" || status == "FULL"
	if t, err := strconv.ParseFloat(read("temp"), 64); err == nil {
		b.Temperature = t / 10 // tenths of a degree
	}
	return b
}

// lookPath searches PATH with os.Stat only. os/exec.LookPath uses faccessat2, which Android's
// app seccomp filter kills the process for (on the linux build; the android build avoids it,
// but this keeps either build safe).
func lookPath(name string) (string, error) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// currentNetwork guesses from the interfaces that are up with an address: wlan* is Wi-Fi,
// rmnet*/ccmni*/pdp*/seth*/clat (Qualcomm, MediaTek, Samsung, 464xlat) is mobile data. Wi-Fi
// wins when both are up, as Android routes through it then.
func currentNetwork() Network {
	ifs, err := net.Interfaces()
	if err != nil {
		return Network{Type: "unknown"}
	}
	wifi, mobile := false, false
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || !hasGlobalAddr(ifc) {
			continue
		}
		name := ifc.Name
		switch {
		case strings.HasPrefix(name, "wlan"):
			wifi = true
		case strings.HasPrefix(name, "rmnet"), strings.HasPrefix(name, "ccmni"),
			strings.HasPrefix(name, "pdp"), strings.HasPrefix(name, "seth"),
			strings.HasPrefix(name, "v4-rmnet"), strings.HasPrefix(name, "clat"):
			mobile = true
		}
	}
	switch {
	case wifi:
		return Network{Type: "wifi"}
	case mobile:
		return Network{Type: "mobile", Metered: true}
	}
	return Network{Type: "unknown"}
}

func hasGlobalAddr(ifc net.Interface) bool {
	addrs, err := ifc.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.IsGlobalUnicast() {
			return true
		}
	}
	return false
}
