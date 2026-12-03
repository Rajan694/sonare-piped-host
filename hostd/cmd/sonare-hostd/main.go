// sonare-hostd runs Sonare's Piped backend on an Android phone (Termux or the Sonare Host app):
// the parts under proot, a Tailscale Funnel address, health checks, updates and a dashboard.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "golang.org/x/crypto/x509roots/fallback" // CA roots when the system has none we can read

	"github.com/Rajan694/sonare-piped-host/hostd/internal/config"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/daemon"
	"github.com/Rajan694/sonare-piped-host/hostd/internal/dns"
)

// useTermuxRoots points Go's TLS at Termux's CA bundle when it has one. Android's own store is
// frozen at the phone's last system update: Android 6 has no Let's Encrypt root (ISRG Root X1
// came in 7.1.1), so the backend and our own Funnel address would fail verification there.
// Go reads SSL_CERT_FILE the first time it needs the system roots, which is after this.
func useTermuxRoots() {
	if os.Getenv("SSL_CERT_FILE") != "" {
		return
	}
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		prefix = "/data/data/com.termux/files/usr"
	}
	if f := prefix + "/etc/tls/cert.pem"; fileExists(f) {
		os.Setenv("SSL_CERT_FILE", f)
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Version is set at build time: -ldflags "-X main.Version=0.1.0".
var Version = "0.1.0-dev"

const localAddr = "127.0.0.1:8099"

const usage = `sonare-hostd: host Sonare's Piped backend on this phone.

Usage:
  sonare-hostd setup --name NAME [--key HEX] [--mode handover|standby] [--manifest URL]
  sonare-hostd run                 run the daemon in the foreground
  sonare-hostd status              summary of what's running
  sonare-hostd connect             start serving
  sonare-hostd disconnect          stop serving
  sonare-hostd check               run the Piped checks now
  sonare-hostd update              download changed parts
  sonare-hostd logs [NAME] [-n N]  NAME: hostd, piped, bg-helper, piped-proxy, tailscale
  sonare-hostd url                 dashboard address with the access token
  sonare-hostd version

The state lives in $SONARE_HOST_HOME (default ~/.sonare-host).
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	useTermuxRoots()
	paths := config.NewPaths(config.DefaultRoot())
	dns.Install()
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "setup":
		err = setup(paths, args)
	case "run":
		err = run(paths)
	case "status":
		err = status(paths)
	case "connect", "disconnect", "update":
		err = post(paths, "/api/"+cmd)
	case "check":
		err = post(paths, "/api/check")
	case "logs":
		err = logs(paths, args)
	case "url":
		var t string
		if t, err = config.Token(paths); err == nil {
			fmt.Printf("http://%s/?token=%s\n", localAddr, t)
		}
	case "version", "--version", "-v":
		fmt.Println(Version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sonare-hostd:", err)
		os.Exit(1)
	}
}

func setup(paths config.Paths, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	name := fs.String("name", "", "a name for this phone, e.g. \"Realme X2\"")
	key := fs.String("key", "", "PIPED_KEY (hex) from the PC's sonare-piped-backend/.env; - reads it from stdin")
	mode := fs.String("mode", "", "handover (default) or standby")
	priority := fs.Int("priority", 0, "standby order, lower first (default 100)")
	manifest := fs.String("manifest", "", "parts manifest URL (default: the latest GitHub release)")
	backend := fs.String("backend", "", "Sonare backend URL (default https://api.sonare.vip)")
	fs.Parse(args)
	if err := paths.Ensure(); err != nil {
		return err
	}
	h, err := config.LoadHost(paths)
	if errors.Is(err, config.ErrNotSetUp) {
		if *name == "" {
			return errors.New("give this phone a --name the first time")
		}
		h = &config.Host{UUID: config.NewUUID()}
	} else if err != nil {
		return err
	}
	if *name != "" {
		h.Name = *name
		h.Slug = config.Slugify(*name)
	}
	if *key == "-" {
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 1024))
		*key = string(b)
	}
	if k := strings.TrimSpace(*key); k != "" {
		h.PipedKey = strings.ToLower(k)
	}
	if *mode != "" {
		h.Mode = *mode
	}
	if *priority != 0 {
		h.Priority = *priority
	}
	if *manifest != "" {
		h.ManifestURL = *manifest
	}
	if *backend != "" {
		h.BackendURL = *backend
	}
	if err := config.SaveHost(paths, h); err != nil {
		return err
	}
	if _, err := config.Token(paths); err != nil {
		return err
	}
	fmt.Printf("Saved %s: %s will appear on your tailnet as %s.\n", paths.HostFile, h.Name, h.Hostname())
	if h.PipedKey == "" {
		fmt.Println("No Piped key yet: add it with `sonare-hostd setup --key <PIPED_KEY>` before connecting.")
	}
	return nil
}

func run(paths config.Paths) error {
	host, err := config.LoadHost(paths)
	if err != nil {
		return err
	}
	token, err := config.Token(paths)
	if err != nil {
		return err
	}
	opt := daemon.Options{
		Proot:       os.Getenv("SONARE_PROOT"),
		BindLocalBG: os.Getenv("SONARE_BG_BIND_ALL") != "1",
		JavaMaxHeap: os.Getenv("SONARE_JAVA_HEAP"),
	}
	if extra := os.Getenv("SONARE_PROOT_ENV"); extra != "" {
		opt.ProotEnv = strings.Split(extra, "\n")
	}
	d, err := daemon.New(Version, paths, host, opt)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", localAddr)
	if err != nil {
		return fmt.Errorf("%s is taken: is sonare-hostd already running? (%w)", localAddr, err)
	}
	srv := &http.Server{Handler: d.LocalHandler(token), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	fmt.Printf("sonare-hostd %s: dashboard at http://%s/?token=%s\n", Version, localAddr, token)

	// Not SIGHUP: Termux starts us under nohup, and closing a terminal mustn't stop hosting.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = d.Run(ctx)
	shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	srv.Shutdown(shut)
	cancel()
	return err
}

func client(paths config.Paths) (*http.Client, string, error) {
	t, err := config.Token(paths)
	return &http.Client{Timeout: 4 * time.Minute}, t, err
}

func call(paths config.Paths, method, path string) ([]byte, error) {
	c, token, err := client(paths)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest(method, "http://"+localAddr+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sonare-hostd isn't running (start it with `sonare-host start`): %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 && resp.StatusCode != 202 {
		return body, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func post(paths config.Paths, path string) error {
	body, err := call(paths, "POST", path)
	if err != nil {
		return err
	}
	fmt.Println(strings.TrimSpace(string(body)))
	return nil
}

func status(paths config.Paths) error {
	body, err := call(paths, "GET", "/api/status")
	if err != nil {
		return err
	}
	var s daemon.Status
	if err := json.Unmarshal(body, &s); err != nil {
		return err
	}
	fmt.Printf("%s (%s), sonare-hostd %s\n", s.Host.Name, s.Host.Hostname, s.Version)
	fmt.Printf("  phase      %s, serving: %v\n", s.Phase, s.Serving)
	if s.PublicURL != "" {
		fmt.Printf("  address    %s (media :8443)\n", s.PublicURL)
	}
	fmt.Printf("  tailscale  %s", s.Tailscale.State)
	if s.Tailscale.AuthURL != "" {
		fmt.Printf(", sign in: %s", s.Tailscale.AuthURL)
	}
	fmt.Println()
	if s.LastError != "" {
		fmt.Printf("  error      %s\n", s.LastError)
	}
	fmt.Printf("  parts      %s\n", orNone(s.Bundle.Version))
	for _, p := range s.Parts {
		extra := ""
		if p.LastError != "" {
			extra = " (" + p.LastError + ")"
		}
		fmt.Printf("    %-12s %s%s\n", p.Name, p.State, extra)
	}
	if s.Check != nil {
		fmt.Printf("  checks     ok=%v at %s\n", s.Check.OK, s.Check.At.Format(time.TimeOnly))
		for _, st := range s.Check.Steps {
			fmt.Printf("    %-8s %-5v %s\n", st.Name, st.OK, st.Detail)
		}
	}
	if s.Reach != nil {
		fmt.Printf("  internet   %s (%s)\n", s.Reach.Summary(), s.Reach.At.Format(time.TimeOnly))
	}
	for name, g := range s.Gates {
		fmt.Printf("  gate %-5s %d requests, %.1f MB out\n", name, g.Requests, float64(g.BytesOut)/1e6)
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "not downloaded"
	}
	return s
}

func logs(paths config.Paths, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	n := fs.Int("n", 100, "lines")
	name := "hostd"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	fs.Parse(args)
	body, err := call(paths, "GET", fmt.Sprintf("/api/logs?name=%s&n=%d", name, *n))
	if err != nil {
		return err
	}
	var lines []struct{ Text string }
	if err := json.Unmarshal(body, &lines); err != nil {
		return err
	}
	for _, l := range lines {
		fmt.Println(l.Text)
	}
	return nil
}
