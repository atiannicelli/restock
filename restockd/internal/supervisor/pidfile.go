package supervisor

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type pidRecord struct {
	PID    int    `json:"pid"`
	Binary string `json:"binary"`
}

func writePidFile(path string, pid int, binary string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(pidRecord{PID: pid, Binary: binary})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// removePidFile removes path if it still records pid.
func removePidFile(path string, pid int) {
	if rec, ok := readPidFile(path); ok && rec.PID == pid {
		_ = os.Remove(path)
	}
}

func readPidFile(path string) (pidRecord, bool) {
	var rec pidRecord
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.PID <= 1 {
		return rec, false
	}
	return rec, true
}

// killOrphan stops the process group recorded in a pid file when it still runs the recorded binary, and removes the
// file. It returns the pid it stopped, or 0.
func killOrphan(path string, grace time.Duration) int {
	rec, ok := readPidFile(path)
	if !ok {
		return 0
	}
	defer os.Remove(path)
	if !processRuns(rec.PID, rec.Binary) {
		return 0
	}
	killGroup(rec.PID, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !alive(rec.PID) {
			return rec.PID
		}
		time.Sleep(50 * time.Millisecond)
	}
	killGroup(rec.PID, syscall.SIGKILL)
	return rec.PID
}

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processRuns reports whether pid is alive and runs binary, so a reused pid is never killed.
func processRuns(pid int, binary string) bool {
	if !alive(pid) {
		return false
	}
	out, err := exec.Command("/bin/ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	comm := filepath.Base(strings.TrimSpace(string(out)))
	want := filepath.Base(binary)
	if comm == "" || want == "" {
		return false
	}
	return comm == want || (len(comm) >= 15 && strings.HasPrefix(want, comm))
}
