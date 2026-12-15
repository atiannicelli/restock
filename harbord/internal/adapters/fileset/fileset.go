// Package fileset holds the fetch, verify and build steps shared by adapters whose versions are plain lists of files.
package fileset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/archive"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/formatcheck"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

const (
	outDir       = "out"
	dlDir        = "dl"
	verifiedFile = "verified.json"
)

// Out returns the folder that holds a version's files after Build: staging/out when it exists, else staging.
func Out(staging string) string {
	o := filepath.Join(staging, outDir)
	if st, err := os.Stat(o); err == nil && st.IsDir() {
		return o
	}
	return staging
}

// Unpacks reports whether unpack names an archive kind (anything but "" and "none").
func Unpacks(unpack string) bool { return unpack != "" && unpack != "none" }

// Dir returns where Fetch puts downloads: staging/dl when they will be unpacked, else staging/out.
func Dir(staging, unpack string) string {
	if Unpacks(unpack) {
		return filepath.Join(staging, dlDir)
	}
	return filepath.Join(staging, outDir)
}

// SafeJoin joins a relative file name onto dir, rejecting names that are absolute or climb out of dir.
func SafeJoin(dir, name string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if name == "" || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: unsafe file name %q", core.ErrFormat, name)
	}
	return filepath.Join(dir, filepath.FromSlash(clean)), nil
}

type verifiedEntry struct {
	Bytes   int64             `json:"bytes"`
	ModTime time.Time         `json:"mod_time"`
	Hashes  map[string]string `json:"hashes"`
}

func loadVerified(staging string) map[string]verifiedEntry {
	m := map[string]verifiedEntry{}
	if b, err := os.ReadFile(filepath.Join(staging, verifiedFile)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveVerified(staging string, m map[string]verifiedEntry) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(staging, verifiedFile), b, 0o644)
}

// Fetch downloads every file of v into staging (see Dir), resuming partial downloads, and reports combined progress.
func Fetch(ctx context.Context, env *core.Env, v *core.Version, staging, unpack string, p core.Progress) error {
	dir := Dir(staging, unpack)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var total int64
	for _, f := range v.Files {
		if f.Bytes < 0 {
			total = -1
			break
		}
		total += f.Bytes
	}
	d := download.New(env)
	verified := loadVerified(staging)
	var done int64
	for _, f := range v.Files {
		dest, err := SafeJoin(dir, f.Name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		base := done
		var fp core.Progress
		if p != nil {
			fp = func(n, _ int64, _ string) { p(base+n, total, f.Name) }
		}
		res, err := d.Download(ctx, f, dest, fp)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		done += res.Bytes
		if st, err := os.Stat(dest); err == nil && f.Checksum != nil && res.Hashes[download.NormalizeAlgorithm(f.Checksum.Algorithm)] != "" {
			verified[f.Name] = verifiedEntry{Bytes: st.Size(), ModTime: st.ModTime(), Hashes: res.Hashes}
			if err := saveVerified(staging, verified); err != nil {
				return err
			}
		}
	}
	if p != nil {
		p(done, total, "")
	}
	return nil
}

// Verify checks every downloaded file's size, checksum and format. Files hashed while downloading are not hashed again.
func Verify(ctx context.Context, env *core.Env, v *core.Version, staging, unpack string) error {
	dir := Dir(staging, unpack)
	if Unpacks(unpack) && !exists(dir) && exists(filepath.Join(staging, outDir)) {
		return nil // already built
	}
	verified := loadVerified(staging)
	for _, f := range v.Files {
		p, err := SafeJoin(dir, f.Name)
		if err != nil {
			return err
		}
		st, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("%w: %s is missing", core.ErrFormat, f.Name)
		}
		if f.Bytes >= 0 && st.Size() != f.Bytes {
			return fmt.Errorf("%w: %s is %d bytes, want %d", core.ErrChecksum, f.Name, st.Size(), f.Bytes)
		}
		if f.Checksum != nil && f.Checksum.Value != "" {
			e, ok := verified[f.Name]
			alg := download.NormalizeAlgorithm(f.Checksum.Algorithm)
			if ok && e.Bytes == st.Size() && e.ModTime.Equal(st.ModTime()) && e.Hashes[alg] != "" {
				if !strings.EqualFold(e.Hashes[alg], f.Checksum.Value) {
					return fmt.Errorf("%w: %s %s is %s, want %s", core.ErrChecksum, f.Name, alg, e.Hashes[alg], f.Checksum.Value)
				}
			} else if err := download.VerifyFile(ctx, p, f); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		if err := formatcheck.Check(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// Build unpacks downloaded archives into staging/out. A single archive is unpacked straight into out; with several,
// each goes into out/<archive name without extension>, and files that are not archives are moved across as they are.
// It does nothing when unpack is "none". It is safe to run again after an interruption.
func Build(ctx context.Context, env *core.Env, v *core.Version, staging, unpack string, p core.Progress) error {
	if !Unpacks(unpack) {
		_ = os.Remove(filepath.Join(staging, verifiedFile))
		return nil
	}
	dl := filepath.Join(staging, dlDir)
	out := filepath.Join(staging, outDir)
	if !exists(dl) {
		if exists(out) {
			return nil
		}
		return fmt.Errorf("%w: nothing was downloaded", core.ErrFormat)
	}
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	single := len(v.Files) == 1
	for i, f := range v.Files {
		if p != nil {
			p(int64(i), int64(len(v.Files)), "unpacking "+f.Name)
		}
		src, err := SafeJoin(dl, f.Name)
		if err != nil {
			return err
		}
		if !single && !IsArchive(f.Name, unpack) {
			dst, err := SafeJoin(out, f.Name)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.Rename(src, dst); err != nil {
				return err
			}
			continue
		}
		dest := out
		if !single {
			dest = filepath.Join(out, StripArchiveExt(path.Base(f.Name)))
		}
		if env != nil && env.Log != nil {
			env.Log.Info("unpacking", "file", f.Name, "kind", unpack)
		}
		if err := archive.Unpack(ctx, src, unpack, dest); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	if p != nil {
		p(int64(len(v.Files)), int64(len(v.Files)), "")
	}
	if err := os.RemoveAll(dl); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(staging, verifiedFile))
	return nil
}

var archiveExts = map[string][]string{
	"zip":    {".zip"},
	"tar.gz": {".tar.gz", ".tgz"},
	"tar.xz": {".tar.xz", ".txz"},
}

// IsArchive reports whether name has an extension of the unpack kind.
func IsArchive(name, unpack string) bool {
	l := strings.ToLower(name)
	for _, e := range archiveExts[unpack] {
		if strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}

// StripArchiveExt removes a known archive extension from a file name.
func StripArchiveExt(name string) string {
	l := strings.ToLower(name)
	for _, kind := range []string{"tar.gz", "tar.xz", "zip"} {
		for _, e := range archiveExts[kind] {
			if strings.HasSuffix(l, e) && len(name) > len(e) {
				return name[:len(name)-len(e)]
			}
		}
	}
	return name
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ErrNoFiles is returned when a source lists nothing that matches the item's config.
var ErrNoFiles = fmt.Errorf("%w: no matching files", core.ErrNotFound)
