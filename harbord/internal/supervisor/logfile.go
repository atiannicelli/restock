package supervisor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// LogFile is an io.Writer that appends to a log file and rotates it before a write would take it past maxBytes. It
// keeps keep files in total: path, then path.1 (the newest rotated) to path.<keep-1>. It is safe for concurrent use.
type LogFile struct {
	path string
	max  int64
	keep int

	mu   sync.Mutex
	f    *os.File
	size int64
}

// NewLogFile returns a LogFile for path. The file and its directory are created on the first write.
func NewLogFile(path string, maxBytes int64, keep int) *LogFile {
	return &LogFile{path: path, max: maxBytes, keep: max(keep, 1)}
}

// Write appends b, rotating first when the file would grow past maxBytes.
func (r *LogFile) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(b)) > r.max {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(b)
	r.size += int64(n)
	return n, err
}

func (r *LogFile) open() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

func (r *LogFile) name(i int) string {
	if i == 0 {
		return r.path
	}
	return r.path + "." + strconv.Itoa(i)
}

func (r *LogFile) rotate() error {
	r.f.Close()
	r.f = nil
	_ = os.Remove(r.name(r.keep - 1))
	for i := r.keep - 2; i >= 0; i-- {
		if err := os.Rename(r.name(i), r.name(i+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return r.open()
}

// Close closes the current file; a later Write reopens it.
func (r *LogFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Tail returns the last n lines across the current and rotated files.
func (r *LogFile) Tail(n int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 {
		return "", nil
	}
	var lines []string
	for i := 0; i < r.keep && len(lines) < n; i++ {
		b, err := os.ReadFile(r.name(i))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		s := strings.TrimRight(string(b), "\n")
		if s == "" {
			continue
		}
		lines = append(strings.Split(s, "\n"), lines...)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}
