package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// sanitize turns a version id into a folder name.
func sanitize(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-.")
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		s = "v"
	}
	return s
}

// versionPath picks the new version's folder, relative to the volume's SnugHarbor/ folder:
// <storage.dir>/<stock_id>/<version>, with a -2, -3… suffix if that folder is taken or is the live one.
func versionPath(root string, it *catalog.Item, stockID, versionID, live string) string {
	dir := it.Storage.Dir
	if dir == "" {
		dir = "library"
	}
	name := sanitize(versionID)
	rel := filepath.Join(dir, stockID, name)
	for n := 2; rel == live || exists(filepath.Join(root, rel)); n++ {
		rel = filepath.Join(dir, stockID, fmt.Sprintf("%s-%d", name, n))
	}
	return rel
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// moveInto renames src to dst. It is idempotent: if src is gone and dst exists the move already happened.
func moveInto(src, dst string) error {
	if exists(dst) {
		if !exists(src) {
			return nil
		}
		return fmt.Errorf("activate: %s already exists", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func skipFile(name string) bool {
	base := filepath.Base(name)
	return base == ".DS_Store" || strings.HasSuffix(base, ".part")
}

// sealDir lists the regular files under dir with their sizes and SHA-256 digests. known holds digests already
// verified against the publisher, by slash-separated name; other files are hashed.
func sealDir(ctx context.Context, dir string, known map[string]string, progress core.Progress) ([]volumes.InventoryFile, error) {
	var files []volumes.InventoryFile
	var total int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || skipFile(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)
		files = append(files, volumes.InventoryFile{Name: rel, Bytes: info.Size(), SHA256: known[rel]})
		total += info.Size()
		return nil
	})
	if err != nil {
		return nil, err
	}
	var done int64
	for i := range files {
		if files[i].SHA256 != "" {
			done += files[i].Bytes
			continue
		}
		base := done
		sum, err := hashFile(ctx, filepath.Join(dir, filepath.FromSlash(files[i].Name)), func(n int64) {
			if progress != nil {
				progress(base+n, total, "Recording checksums")
			}
		})
		if err != nil {
			return nil, err
		}
		files[i].SHA256 = sum
		done += files[i].Bytes
	}
	return files, nil
}

// hashFile returns a file's SHA-256 in lower-case hex, reporting bytes read.
func hashFile(ctx context.Context, path string, read func(n int64)) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		k, err := f.Read(buf)
		if k > 0 {
			h.Write(buf[:k])
			n += int64(k)
			if read != nil {
				read(n)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// filesHash identifies a version's content from its files' names and digests.
func filesHash(files []volumes.InventoryFile) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00%s\n", f.Name, f.Bytes, f.SHA256)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// dirSize is the total size of the regular files under path.
func dirSize(path string) int64 {
	var n int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// copyTree copies the regular files and folders under src into dst, reporting progress.
func copyTree(ctx context.Context, src, dst string, progress core.Progress) error {
	total := dirSize(src)
	var done int64
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		base := done
		if err := copyFile(ctx, path, target, info.Mode().Perm(), func(n int64) {
			if progress != nil {
				progress(base+n, total, "Copying")
			}
		}); err != nil {
			return err
		}
		done += info.Size()
		return nil
	})
}

func copyFile(ctx context.Context, src, dst string, mode fs.FileMode, wrote func(n int64)) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			out.Close()
			return err
		}
		k, rerr := in.Read(buf)
		if k > 0 {
			if _, err := out.Write(buf[:k]); err != nil {
				out.Close()
				return err
			}
			n += int64(k)
			wrote(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	return out.Close()
}
