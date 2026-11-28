// Package dns makes name lookups work on Android, which has no /etc/resolv.conf: Go's own
// resolver would otherwise ask 127.0.0.1:53 and fail. Install points net.DefaultResolver at real
// servers, and ResolvConf gives the same servers to the proot parts.
package dns

import (
	"bufio"
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// Fallback servers when the device's own aren't known.
var Fallback = []string{"1.1.1.1", "8.8.8.8"}

var (
	mu      sync.RWMutex
	servers []string
)

// Servers returns the servers in use.
func Servers() []string {
	mu.RLock()
	defer mu.RUnlock()
	return append([]string(nil), servers...)
}

// Set replaces the servers (the Android app passes the current network's DNS when it changes).
func Set(list []string) {
	var clean []string
	for _, s := range list {
		s = strings.TrimSpace(s)
		if ip := net.ParseIP(s); ip != nil && !ip.IsLoopback() {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		clean = Fallback
	}
	mu.Lock()
	servers = clean
	mu.Unlock()
}

// Install sets the servers from, in order: SONARE_DNS (comma-separated), resolv.conf files that
// exist (/etc, then Termux's $PREFIX/etc), and the fallback list; then routes every lookup in
// this process through them.
func Install() {
	var list []string
	if env := os.Getenv("SONARE_DNS"); env != "" {
		list = strings.Split(env, ",")
	}
	if len(list) == 0 {
		paths := []string{"/etc/resolv.conf"}
		if p := os.Getenv("PREFIX"); p != "" {
			paths = append(paths, p+"/etc/resolv.conf")
		}
		for _, p := range paths {
			if l := readResolvConf(p); len(l) > 0 {
				list = l
				break
			}
		}
	}
	Set(list)
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			var lastErr error
			for _, s := range Servers() {
				c, err := d.DialContext(ctx, network, net.JoinHostPort(s, "53"))
				if err == nil {
					return c, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

func readResolvConf(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			if ip := net.ParseIP(fields[1]); ip != nil && !ip.IsLoopback() {
				out = append(out, fields[1])
			}
		}
	}
	return out
}

// ResolvConf is the resolv.conf written into each part's filesystem.
func ResolvConf() string {
	var b strings.Builder
	for _, s := range Servers() {
		b.WriteString("nameserver " + s + "\n")
	}
	b.WriteString("options timeout:3 attempts:2\n")
	return b.String()
}

// Hosts is the /etc/hosts written into each part's filesystem.
const Hosts = "127.0.0.1 localhost\n::1 localhost ip6-localhost ip6-loopback\n"
