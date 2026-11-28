// Package config holds sonare-hostd's on-disk state: host.json, the local API token and the
// directory layout under the state dir.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ModeHandover = "handover"
	ModeStandby  = "standby"

	DefaultManifestURL = "https://github.com/Rajan694/sonare-piped-host/releases/latest/download/manifest.json"
	DefaultBackendURL  = "https://api.sonare.vip"
	HostnamePrefix     = "sonare-host-"
)

// Host is host.json: who this phone is and how it serves.
type Host struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`     // human name, e.g. "Realme X2"
	Slug        string `json:"slug"`     // tailnet hostname suffix: sonare-host-<slug>
	PipedKey    string `json:"pipedKey"` // X-Sonare-Key, shared with the backend
	Mode        string `json:"mode"`     // handover (default) or standby
	Priority    int    `json:"priority"` // standby order, lower first
	BackendURL  string `json:"backendUrl"`
	ManifestURL string `json:"manifestUrl"`
	// AutoConnect makes `run` start serving at boot when it was serving before.
	AutoConnect bool `json:"autoConnect"`
}

// Paths is the layout under the state dir.
type Paths struct {
	Root      string // state dir
	HostFile  string
	TokenFile string
	Tsnet     string // tsnet state
	Parts     string // unpacked bundle parts
	Run       string // generated config, sockets, proot tmp
	Logs      string
}

func NewPaths(root string) Paths {
	return Paths{
		Root:      root,
		HostFile:  filepath.Join(root, "host.json"),
		TokenFile: filepath.Join(root, "api-token"),
		Tsnet:     filepath.Join(root, "tsnet"),
		Parts:     filepath.Join(root, "parts"),
		Run:       filepath.Join(root, "run"),
		Logs:      filepath.Join(root, "logs"),
	}
}

// DefaultRoot is $SONARE_HOST_HOME, else ~/.sonare-host.
func DefaultRoot() string {
	if d := os.Getenv("SONARE_HOST_HOME"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".sonare-host")
}

func (p Paths) Ensure() error {
	for _, d := range []string{p.Root, p.Tsnet, p.Parts, p.Run, p.Logs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

var ErrNotSetUp = errors.New("not set up yet: run `sonare-hostd setup` first")

func LoadHost(p Paths) (*Host, error) {
	b, err := os.ReadFile(p.HostFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotSetUp
	}
	if err != nil {
		return nil, err
	}
	var h Host
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, fmt.Errorf("%s: %w", p.HostFile, err)
	}
	h.applyDefaults()
	return &h, h.Validate()
}

func (h *Host) applyDefaults() {
	if h.Mode == "" {
		h.Mode = ModeHandover
	}
	if h.Priority == 0 {
		h.Priority = 100
	}
	if h.BackendURL == "" {
		h.BackendURL = DefaultBackendURL
	}
	if h.ManifestURL == "" {
		h.ManifestURL = DefaultManifestURL
	}
	if h.Slug == "" {
		h.Slug = Slugify(h.Name)
	}
}

var keyRe = regexp.MustCompile(`^[0-9a-f]{32,128}$`)

func (h *Host) Validate() error {
	switch {
	case h.UUID == "":
		return errors.New("host.json: uuid is empty")
	case h.Slug == "":
		return errors.New("host.json: name gives an empty hostname")
	case h.PipedKey != "" && !keyRe.MatchString(h.PipedKey):
		return errors.New("host.json: pipedKey must be hex (the PIPED_KEY from the PC's .env)")
	case h.Mode != ModeHandover && h.Mode != ModeStandby:
		return fmt.Errorf("host.json: mode must be %q or %q", ModeHandover, ModeStandby)
	}
	return nil
}

// Hostname is the tailnet machine name this phone asks for.
func (h *Host) Hostname() string { return HostnamePrefix + h.Slug }

func SaveHost(p Paths, h *Host) error {
	h.applyDefaults()
	if err := h.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p.HostFile, append(b, '\n'), 0o600)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify turns "Realme X2 (spare)" into "realme-x2-spare", short enough for a DNS label.
func Slugify(name string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Token returns the local API token, creating it on first use.
func Token(p Paths) (string, error) {
	b, err := os.ReadFile(p.TokenFile)
	if err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	t := hex.EncodeToString(raw[:])
	return t, WriteFileAtomic(p.TokenFile, []byte(t+"\n"), 0o600)
}

func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
