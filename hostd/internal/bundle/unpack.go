package bundle

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// UnpackTarZst unpacks an image filesystem into dir. It goes through os.Root, so a crafted entry
// or an absolute symlink inside the image can't make it write outside dir. Android refuses hard
// links, so those become copies; device nodes and fifos are skipped (proot binds /dev from the
// host). Ownership isn't kept: everything belongs to the app's own user.
func UnpackTarZst(archive, dir string) (int, error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	return unpackTar(zr, dir)
}

func unpackTar(r io.Reader, dir string) (int, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()

	var links [][2]string // hard links, copied once every regular file exists
	count := 0
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		name := clean(h.Name)
		if name == "" {
			continue
		}
		count++
		mode := fs.FileMode(h.Mode).Perm()
		switch h.Typeflag {
		case tar.TypeDir:
			// Directories keep 0755: chmod through os.Root uses fchmodat2, which Android's app
			// seccomp filter kills the process for (SIGSYS), and nothing here needs other modes.
			if err := root.MkdirAll(name, 0o755); err != nil {
				return count, err
			}
		case tar.TypeReg:
			if err := ensureParent(root, name); err != nil {
				return count, err
			}
			root.Remove(name)
			out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o600)
			if err != nil {
				return count, err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return count, err
			}
			if err := out.Close(); err != nil {
				return count, err
			}
		case tar.TypeSymlink:
			if err := ensureParent(root, name); err != nil {
				return count, err
			}
			root.Remove(name)
			if err := root.Symlink(h.Linkname, name); err != nil {
				return count, fmt.Errorf("symlink %s: %w", name, err)
			}
		case tar.TypeLink:
			links = append(links, [2]string{clean(h.Linkname), name})
		default:
			// char/block devices, fifos: not needed, and Android won't let us make them.
		}
	}
	for _, l := range links {
		if err := copyInRoot(root, l[0], l[1]); err != nil {
			return count, fmt.Errorf("hard link %s -> %s: %w", l[1], l[0], err)
		}
	}
	return count, nil
}

func clean(name string) string {
	name = path.Clean("/" + name)
	name = strings.TrimPrefix(name, "/")
	if name == "." {
		return ""
	}
	return name
}

func ensureParent(root *os.Root, name string) error {
	if d := path.Dir(name); d != "." {
		return root.MkdirAll(d, 0o755)
	}
	return nil
}

func copyInRoot(root *os.Root, from, to string) error {
	in, err := root.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("target isn't a regular file")
	}
	if err := ensureParent(root, to); err != nil {
		return err
	}
	root.Remove(to)
	out, err := root.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
