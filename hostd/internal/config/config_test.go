package config

import (
	"strings"
	"testing"
)

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Realme X2":              "realme-x2",
		"  Pixel 6 (spare)  ":    "pixel-6-spare",
		"Ünïcode__phone!!":       "n-code-phone",
		strings.Repeat("ab", 40): strings.Repeat("ab", 20),
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSaveAndLoad(t *testing.T) {
	p := NewPaths(t.TempDir())
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHost(p); err != ErrNotSetUp {
		t.Fatalf("want ErrNotSetUp, got %v", err)
	}
	h := &Host{UUID: NewUUID(), Name: "Realme X2", PipedKey: strings.Repeat("ab", 32)}
	if err := SaveHost(p, h); err != nil {
		t.Fatal(err)
	}
	got, err := LoadHost(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hostname() != "sonare-host-realme-x2" || got.Mode != ModeHandover || got.ManifestURL != DefaultManifestURL {
		t.Fatalf("%+v", got)
	}
	h.PipedKey = "not-hex"
	if err := SaveHost(p, h); err == nil {
		t.Fatal("a non-hex key should be refused")
	}
}

func TestTokenIsStable(t *testing.T) {
	p := NewPaths(t.TempDir())
	p.Ensure()
	a, err := Token(p)
	if err != nil || len(a) != 64 {
		t.Fatalf("%q %v", a, err)
	}
	b, _ := Token(p)
	if a != b {
		t.Fatal("token changed between calls")
	}
}
