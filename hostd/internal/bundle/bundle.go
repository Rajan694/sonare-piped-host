// Package bundle downloads the parts a phone runs (manifest.json from the latest release), checks
// each part's sha256, unpacks it, and switches parts/state.json to the new set atomically. The
// previous version of each part stays on disk for one update, for rollback.
package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Part names in the manifest.
const (
	JRE   = "jre"   // eclipse-temurin root filesystem
	Piped = "piped" // piped.jar
	BG    = "bg"    // bg-helper root filesystem
	Proxy = "proxy" // piped-proxy root filesystem
)

var Names = []string{JRE, Piped, BG, Proxy}

type Part struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Source string `json:"source"`
}

type Manifest struct {
	Format   int             `json:"format"`
	Version  string          `json:"version"`
	Created  string          `json:"created"`
	MinHostd string          `json:"minHostd"`
	Parts    map[string]Part `json:"parts"`
}

// State is parts/state.json: which unpacked version of each part is current.
type State struct {
	Version string            `json:"version"`
	Parts   map[string]string `json:"parts"` // name -> sha256
	Sources map[string]string `json:"sources"`
}

type Store struct {
	Dir    string // parts dir
	Client *http.Client
	Logf   func(format string, args ...any)
	// Progress, when set, is told how far the current download is.
	Progress func(part string, done, total int64)
}

func (s *Store) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Store) statePath() string { return filepath.Join(s.Dir, "state.json") }

func (s *Store) State() (*State, error) {
	b, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return &State{Parts: map[string]string{}, Sources: map[string]string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	if st.Parts == nil {
		st.Parts = map[string]string{}
	}
	if st.Sources == nil {
		st.Sources = map[string]string{}
	}
	return &st, nil
}

// Ready says whether every part is unpacked.
func (s *Store) Ready() bool {
	st, err := s.State()
	if err != nil {
		return false
	}
	for _, n := range Names {
		if st.Parts[n] == "" {
			return false
		}
	}
	return true
}

// Dir of the current version of a part: a root filesystem (rootfs/) or a folder with piped.jar.
func (s *Store) PartDir(name string) (string, error) {
	st, err := s.State()
	if err != nil {
		return "", err
	}
	sum := st.Parts[name]
	if sum == "" {
		return "", fmt.Errorf("part %s isn't installed yet", name)
	}
	return filepath.Join(s.Dir, name, short(sum)), nil
}

func short(sum string) string {
	if len(sum) > 16 {
		return sum[:16]
	}
	return sum
}

func (s *Store) FetchManifest(ctx context.Context, manifestURL string) (*Manifest, error) {
	body, err := s.get(ctx, manifestURL)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if m.Format != 1 {
		return nil, fmt.Errorf("manifest format %d isn't supported by this sonare-hostd; update it", m.Format)
	}
	for _, n := range Names {
		p, ok := m.Parts[n]
		if !ok || len(p.SHA256) != 64 || p.File == "" || strings.Contains(p.File, "/") {
			return nil, fmt.Errorf("manifest: part %s is missing or malformed", n)
		}
	}
	return &m, nil
}

// Update brings every part to the manifest's version. It returns the parts that changed.
func (s *Store) Update(ctx context.Context, manifestURL string, m *Manifest) ([]string, error) {
	st, err := s.State()
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(manifestURL)
	if err != nil {
		return nil, err
	}
	var changed []string
	next := &State{Version: m.Version, Parts: map[string]string{}, Sources: map[string]string{}}
	for _, n := range Names {
		p := m.Parts[n]
		next.Parts[n] = p.SHA256
		next.Sources[n] = p.Source
		if st.Parts[n] == p.SHA256 {
			if _, err := os.Stat(filepath.Join(s.Dir, n, short(p.SHA256))); err == nil {
				continue
			}
		}
		u := base.ResolveReference(&url.URL{Path: path.Join(path.Dir(base.Path), p.File)})
		if base.Scheme == "file" {
			u = &url.URL{Scheme: "file", Path: filepath.Join(filepath.Dir(base.Path), p.File)}
		}
		s.logf("downloading %s (%.1f MB)", n, float64(p.Size)/1e6)
		if err := s.install(ctx, n, p, u.String()); err != nil {
			return changed, fmt.Errorf("%s: %w", n, err)
		}
		changed = append(changed, n)
	}
	b, _ := json.MarshalIndent(next, "", "  ")
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return changed, err
	}
	if err := os.Rename(tmp, s.statePath()); err != nil {
		return changed, err
	}
	s.prune(st, next)
	return changed, nil
}

// prune keeps, for each part, only the current and the previous version.
func (s *Store) prune(prev, cur *State) {
	for _, n := range Names {
		keep := map[string]bool{short(cur.Parts[n]): true, short(prev.Parts[n]): true}
		entries, _ := os.ReadDir(filepath.Join(s.Dir, n))
		for _, e := range entries {
			if !keep[e.Name()] {
				os.RemoveAll(filepath.Join(s.Dir, n, e.Name()))
			}
		}
	}
}

func (s *Store) install(ctx context.Context, name string, p Part, src string) error {
	dlDir := filepath.Join(s.Dir, ".download")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		return err
	}
	tmpFile := filepath.Join(dlDir, p.File+".partial")
	if err := s.download(ctx, name, src, tmpFile, p); err != nil {
		return err
	}
	defer os.Remove(tmpFile)

	final := filepath.Join(s.Dir, name, short(p.SHA256))
	staging := final + ".unpacking"
	os.RemoveAll(staging)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return err
	}
	if strings.HasSuffix(p.File, ".jar") {
		if err := os.Rename(tmpFile, filepath.Join(staging, "piped.jar")); err != nil {
			return err
		}
	} else {
		s.logf("unpacking %s", name)
		start := time.Now()
		n, err := UnpackTarZst(tmpFile, filepath.Join(staging, "rootfs"))
		if err != nil {
			os.RemoveAll(staging)
			return err
		}
		s.logf("unpacked %s: %d entries in %s", name, n, time.Since(start).Round(time.Second))
	}
	os.RemoveAll(final)
	return os.Rename(staging, final)
}

func (s *Store) download(ctx context.Context, name, src, dst string, p Part) error {
	body, err := s.get(ctx, src)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	var done int64
	buf := make([]byte, 256<<10)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return werr
			}
			h.Write(buf[:n])
			done += int64(n)
			if s.Progress != nil {
				s.Progress(name, done, p.Size)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != p.SHA256 {
		os.Remove(dst)
		return fmt.Errorf("checksum mismatch: got %s, want %s", got[:16], p.SHA256[:16])
	}
	return nil
}

// get opens an http(s) or file URL. file:// is for testing with a local bundle/out.
func (s *Store) get(ctx context.Context, raw string) (io.ReadCloser, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "file" {
		return os.Open(u.Path)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sonare-hostd")
	c := s.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", raw, resp.Status)
	}
	return resp.Body, nil
}
