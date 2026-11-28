package bundle

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

type entry struct {
	name, link, body string
	typ              byte
	mode             int64
}

func makeTar(t *testing.T, entries []entry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body))}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	return &buf
}

func TestUnpackLinksAndModes(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []entry{
		{name: "usr/", typ: tar.TypeDir, mode: 0o755},
		{name: "usr/bin/perl", typ: tar.TypeReg, body: "#!perl", mode: 0o755},
		{name: "usr/bin/perl5.40", link: "usr/bin/perl", typ: tar.TypeLink},
		{name: "etc/localtime", link: "/usr/share/zoneinfo/UTC", typ: tar.TypeSymlink},
		{name: "dev/console", typ: tar.TypeChar},
	})
	n, err := unpackTar(buf, dir)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("count %d", n)
	}
	b, err := os.ReadFile(filepath.Join(dir, "usr/bin/perl5.40"))
	if err != nil || string(b) != "#!perl" {
		t.Fatalf("hard link copy: %q %v", b, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "usr/bin/perl5.40")); fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("copy lost the exec bit: %v", fi.Mode())
	}
	if l, err := os.Readlink(filepath.Join(dir, "etc/localtime")); err != nil || l != "/usr/share/zoneinfo/UTC" {
		t.Fatalf("absolute symlink kept as-is for proot: %q %v", l, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "dev/console")); !os.IsNotExist(err) {
		t.Fatalf("device node should be skipped")
	}
}

func TestUnpackStaysInside(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "rootfs")
	buf := makeTar(t, []entry{
		{name: "../escape.txt", typ: tar.TypeReg, body: "x"},
		{name: "evil", link: "/", typ: tar.TypeSymlink},
		{name: "evil/etc/passwd", typ: tar.TypeReg, body: "pwned"},
	})
	_, err := unpackTar(buf, dir)
	if _, serr := os.Stat(filepath.Join(parent, "escape.txt")); serr == nil {
		t.Fatal("wrote outside the root via ..")
	}
	if _, serr := os.Stat("/etc/passwd.pwned"); serr == nil {
		t.Fatal("impossible")
	}
	// Writing through the "evil" symlink must fail rather than follow it out of the root.
	if err == nil {
		b, _ := os.ReadFile("/etc/passwd")
		if bytes.Contains(b, []byte("pwned")) {
			t.Fatal("followed a symlink out of the root")
		}
		t.Fatal("expected an error writing through a symlink that leaves the root")
	}
	if b, rerr := os.ReadFile(filepath.Join(dir, "escape.txt")); rerr != nil || string(b) != "x" {
		t.Fatalf(".. should be cleaned to the root: %q %v", b, rerr)
	}
}
