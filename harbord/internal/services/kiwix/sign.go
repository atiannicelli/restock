package kiwix

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// signBinary gives a file a regular ad-hoc code signature. It is a variable so tests can replace it.
var signBinary = func(path string) error {
	out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("codesign: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// signedCopy returns the path of a copy of the kiwix-serve binary that carries a regular ad-hoc signature, and falls
// back to the original when it can't make one.
//
// kiwix-tools ships kiwix-serve with only the signature the linker adds. macOS then does not let it use the Full Disk
// Access the daemon has, although the daemon is its responsible process, so every book on an external drive answers
// "not found" until kiwix-serve is added to Full Disk Access by hand, and again after every update. The other runtimes
// (Jellyfin's, for one) carry a regular ad-hoc signature and read the drives with the daemon's access.
//
// The downloaded runtime is left alone, so its recorded sizes and digests stay valid.
func (s *Service) signedCopy(bin string) string {
	if runtime.GOOS != "darwin" {
		return bin
	}
	dest := filepath.Join(s.cfg.KiwixDir(), "bin", "kiwix-serve")
	stamp, err := stampOf(bin)
	if err != nil {
		s.log.Warn("kiwix: can't sign a copy of kiwix-serve", "err", err)
		return bin
	}
	if b, err := os.ReadFile(dest + ".from"); err == nil && string(b) == stamp {
		if _, err := os.Stat(dest); err == nil {
			return dest
		}
	}
	if err := copyAndSign(bin, dest); err != nil {
		s.log.Warn("kiwix: can't sign a copy of kiwix-serve; macOS may not let it read external drives", "err", err)
		return bin
	}
	if err := os.WriteFile(dest+".from", []byte(stamp), 0o644); err != nil {
		s.log.Warn("kiwix: can't record the signed copy", "err", err)
	}
	s.log.Info("kiwix: signed a copy of kiwix-serve", "from", bin, "to", dest)
	return dest
}

// stampOf identifies a file by its path, size and time, so a changed runtime gets a new copy.
func stampOf(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s\n%d\n%d", path, st.Size(), st.ModTime().UnixNano()), nil
}

// copyAndSign writes src to dest through a temporary file, so a half-written copy is never run.
func copyAndSign(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".kiwix-serve-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	if err := signBinary(tmp.Name()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}
