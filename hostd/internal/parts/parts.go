// Package parts describes how each Piped part runs under proot: its root filesystem, binds,
// environment, command, and how to tell it's ready. It also writes Piped's config.properties.
package parts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rajan694/sonare-piped-host/hostd/internal/bundle"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/config"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/dns"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/stack"
)

// Loopback ports. Nothing listens on another interface, so a café's Wi-Fi can't reach them.
const (
	PipedAddr = "127.0.0.1:18090"
	ProxyAddr = "127.0.0.1:18091"
	BGAddr    = "127.0.0.1:3000"
)

// Env is what the part commands need from the host.
type Env struct {
	Paths config.Paths
	Store *bundle.Store
	// Proot is the proot binary (Termux: from PATH; the app passes its own).
	Proot string
	// ExtraEnv is added to proot's own environment (the app sets PROOT_LOADER, LD_LIBRARY_PATH).
	ExtraEnv []string
	// PublicURL is https://<this phone's Funnel name>; the proxy is the same host on :8443.
	PublicURL func() string
	// BindLocalBG wraps Bun.serve so bg-helper listens on loopback only.
	BindLocalBG bool
	// JavaMaxHeap is -Xmx for Piped, e.g. "1G".
	JavaMaxHeap string
}

const guestPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/java/openjdk/bin"

// Specs returns the parts in start order.
func Specs(e Env) []stack.Spec {
	return []stack.Spec{
		{
			Name:         "bg-helper",
			ReadyTimeout: 90 * time.Second,
			Ready:        stack.TCPReady(BGAddr),
			Cmd: func() (*exec.Cmd, error) {
				root, err := e.rootfs(bundle.BG)
				if err != nil {
					return nil, err
				}
				argv := []string{"bun", "dist/index.js"}
				if e.BindLocalBG {
					if err := writeGuestFile(root, "sonare/bind-local.js", bindLocalJS); err != nil {
						return nil, err
					}
					argv = []string{"bun", "--preload", "/sonare/bind-local.js", "dist/index.js"}
				}
				return e.proot(root, "/app", nil, []string{"NODE_ENV=production"}, argv...), nil
			},
		},
		{
			Name:         "piped-proxy",
			ReadyTimeout: 60 * time.Second,
			Ready:        stack.TCPReady(ProxyAddr),
			Cmd: func() (*exec.Cmd, error) {
				root, err := e.rootfs(bundle.Proxy)
				if err != nil {
					return nil, err
				}
				return e.proot(root, "/app", nil, []string{"BIND=" + ProxyAddr}, "/app/piped-proxy"), nil
			},
		},
		{
			Name:         "piped",
			ReadyTimeout: 4 * time.Minute,
			Ready:        stack.HTTPReady("http://" + PipedAddr + "/healthcheck"),
			Cmd: func() (*exec.Cmd, error) {
				root, err := e.rootfs(bundle.JRE)
				if err != nil {
					return nil, err
				}
				jarDir, err := e.Store.PartDir(bundle.Piped)
				if err != nil {
					return nil, err
				}
				cfg := filepath.Join(e.Paths.Run, "piped-config.properties")
				if err := os.WriteFile(cfg, []byte(PipedConfig(e.PublicURL())), 0o600); err != nil {
					return nil, err
				}
				if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
					return nil, err
				}
				heap := e.JavaMaxHeap
				if heap == "" {
					heap = "1G"
				}
				binds := [][2]string{
					{filepath.Join(jarDir, "piped.jar"), "/app/piped.jar"},
					{cfg, "/app/config.properties"},
				}
				return e.proot(root, "/app", binds, nil,
					"java", "-server", "-Xmx"+heap, "-XX:+UseG1GC", "-XX:+UseStringDeduplication",
					"-Djdbc.drivers=org.hsqldb.jdbc.JDBCDriver", "-jar", "/app/piped.jar"), nil
			},
		},
	}
}

func (e Env) rootfs(name string) (string, error) {
	dir, err := e.Store.PartDir(name)
	if err != nil {
		return "", err
	}
	root := filepath.Join(dir, "rootfs")
	if !stack.Exists(root) {
		return "", fmt.Errorf("%s isn't unpacked (run an update)", name)
	}
	if err := writeGuestFile(root, "etc/resolv.conf", dns.ResolvConf()); err != nil {
		return "", err
	}
	if err := writeGuestFile(root, "etc/hosts", dns.Hosts); err != nil {
		return "", err
	}
	return root, nil
}

func (e Env) proot(root, workdir string, binds [][2]string, env []string, argv ...string) *exec.Cmd {
	tmp := filepath.Join(e.Paths.Run, "tmp")
	os.MkdirAll(tmp, 0o700)
	args := []string{"--kill-on-exit", "--link2symlink", "-r", root,
		"-b", "/dev", "-b", "/proc", "-b", "/sys", "-b", tmp + ":/tmp"}
	for _, b := range binds {
		args = append(args, "-b", b[0]+":"+b[1])
	}
	args = append(args, "-w", workdir, "/usr/bin/env", "-i", "HOME=/root", "LANG=C.UTF-8", "TZ=UTC", guestPath)
	args = append(args, env...)
	args = append(args, argv...)
	cmd := exec.Command(e.Proot, args...)
	ptmp := filepath.Join(e.Paths.Run, "proot-tmp")
	os.MkdirAll(ptmp, 0o700)
	// Termux's LD_PRELOAD (termux-exec) must not reach proot or the guest.
	var base []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LD_PRELOAD=") {
			base = append(base, kv)
		}
	}
	cmd.Env = append(base, "PROOT_TMP_DIR="+ptmp)
	cmd.Env = append(cmd.Env, e.ExtraEnv...)
	return cmd
}

// writeGuestFile replaces a file inside a root filesystem (removing a symlink first, so we
// never write through it to somewhere else).
func writeGuestFile(root, rel, content string) error {
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		os.Remove(p)
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

// bindLocalJS makes bg-helper (which calls Elysia's .listen(3000), i.e. every interface) listen
// on loopback only.
const bindLocalJS = `// Written by sonare-hostd: keep bg-helper off the phone's Wi-Fi.
const serve = Bun.serve.bind(Bun);
Bun.serve = (options) => serve({ ...options, hostname: "127.0.0.1" });
`

// PipedConfig is Piped's config.properties on a phone: loopback only, in-memory HSQLDB
// (sql.syntax_pgs, because Piped's HSQLDB migration still uses Postgres types), no timers or
// registration, and media URLs pointing at this phone's Funnel proxy port.
func PipedConfig(publicURL string) string {
	proxy := strings.TrimSuffix(publicURL, "/") + ":8443"
	if publicURL == "" {
		proxy = "http://" + ProxyAddr
		publicURL = "http://" + PipedAddr
	}
	lines := []string{
		"# Written by sonare-hostd on every start; edits here are overwritten.",
		"PORT:18090",
		"BIND_ADDRESS:127.0.0.1",
		"HTTP_WORKERS:2",
		"PROXY_PART:" + proxy,
		"API_URL:" + publicURL,
		"FRONTEND_URL:https://piped.video",
		"BG_HELPER_URL:http://" + BGAddr,
		"DISABLE_REGISTRATION:true",
		"DISABLE_TIMERS:true",
		"DISABLE_RYD:true",
		"DISABLE_LBRY:true",
		"SPONSORBLOCK_SERVERS:",
		"MATRIX_SERVER:",
		"COMPROMISED_PASSWORD_CHECK:false",
		"CONSENT_COOKIE:true",
		"FEED_RETENTION:1",
		"SUBSCRIPTIONS_EXPIRY:30",
		"hibernate.connection.url:jdbc:hsqldb:mem:piped;sql.syntax_pgs=true",
		"hibernate.connection.driver_class:org.hsqldb.jdbc.JDBCDriver",
		"hibernate.connection.username:sa",
		"hibernate.connection.password:",
	}
	return strings.Join(lines, "\n") + "\n"
}
