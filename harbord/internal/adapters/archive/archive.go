// Package archive unpacks downloaded zip and tar archives safely with the system bsdtar.
package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// TarPath is the tar binary used to list and extract archives. macOS's /usr/bin/tar is bsdtar, which reads zip too.
var TarPath = "/usr/bin/tar"

func tarBin() string {
	if _, err := os.Stat(TarPath); err == nil {
		return TarPath
	}
	if p, err := exec.LookPath("bsdtar"); err == nil {
		return p
	}
	return "tar"
}

// Kinds lists the unpack kinds the manifest allows besides "none".
var Kinds = []string{"zip", "tar.gz", "tar.xz"}

// Supported reports whether kind is an unpack kind (not "none").
func Supported(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// List returns an archive's entry names.
func List(ctx context.Context, path string) ([]string, error) {
	out, err := run(ctx, "-t", "-f", path)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

func run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, tarBin(), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		return nil, fmt.Errorf("%w: tar %s: %v: %s", core.ErrFormat, args[0], err, msg)
	}
	return out, nil
}

// CheckNames rejects absolute paths and parent-directory components.
func CheckNames(names []string) error {
	for _, n := range names {
		clean := strings.ReplaceAll(n, `\`, "/")
		if strings.HasPrefix(clean, "/") || filepath.IsAbs(n) || (len(clean) > 1 && clean[1] == ':') {
			return fmt.Errorf("%w: archive entry %q is an absolute path", core.ErrFormat, n)
		}
		for _, part := range strings.Split(clean, "/") {
			if part == ".." {
				return fmt.Errorf("%w: archive entry %q escapes the destination", core.ErrFormat, n)
			}
		}
	}
	return nil
}

// Unpack extracts an archive of the given kind (zip, tar.gz, tar.xz) into dest, refusing entries that would land
// outside it.
func Unpack(ctx context.Context, path, kind, dest string) error {
	if !Supported(kind) {
		return fmt.Errorf("%w %q", ErrUnsupported, kind)
	}
	names, err := List(ctx, path)
	if err != nil {
		return err
	}
	if err := CheckNames(names); err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if _, err := run(ctx, "-x", "-f", path, "-C", dest); err != nil {
		return err
	}
	return CheckContained(dest)
}

// CheckContained walks dir and fails if any symlink points outside it.
func CheckContained(dir string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	root = filepath.Clean(root)
	inside := func(p string) bool {
		return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !inside(filepath.Clean(p)) {
			return fmt.Errorf("%w: %s is outside %s", core.ErrFormat, p, root)
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(p)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		target = filepath.Clean(target)
		if resolved, err := filepath.EvalSymlinks(target); err == nil {
			target = resolved
		}
		if !inside(target) {
			return fmt.Errorf("%w: symlink %s points outside the archive", core.ErrFormat, strings.TrimPrefix(p, root+"/"))
		}
		return nil
	})
}

// StripTopDir moves the contents of dir's only subdirectory up into dir, for archives that wrap everything in one
// top-level folder. It does nothing when dir holds anything else.
func StripTopDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return nil
	}
	top := filepath.Join(dir, entries[0].Name())
	tmp := filepath.Join(dir, ".strip-"+entries[0].Name())
	if err := os.Rename(top, tmp); err != nil {
		return err
	}
	children, err := os.ReadDir(tmp)
	if err != nil {
		return err
	}
	for _, c := range children {
		if err := os.Rename(filepath.Join(tmp, c.Name()), filepath.Join(dir, c.Name())); err != nil {
			return err
		}
	}
	return os.Remove(tmp)
}

// IsBSDTar reports whether the tar in use can read zip files.
func IsBSDTar() bool {
	out, err := exec.Command(tarBin(), "--version").Output()
	return err == nil && bytes.Contains(out, []byte("bsdtar"))
}

// ErrUnsupported is returned for unpack kinds the manifest doesn't define.
var ErrUnsupported = errors.New("unsupported unpack kind")
