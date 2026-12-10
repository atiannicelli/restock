// Package sysinfo reports host facts and the model-fit rule from docs/architecture.md.
package sysinfo

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

// Host is the host block of the admin System schema.
type Host struct {
	Model              string `json:"model"`
	Chip               string `json:"chip"`
	MacOSVersion       string `json:"macos_version"`
	MemoryBytes        int64  `json:"memory_bytes"`
	GPUWorkingSetBytes int64  `json:"gpu_working_set_bytes"`
	CPUCores           int    `json:"cpu_cores,omitempty"`
	ComputerName       string `json:"computer_name"`
	LocalHostname      string `json:"local_hostname"`
}

const gib = int64(1) << 30

var (
	once sync.Once
	host Host
)

// Get returns host facts, computed once.
func Get() Host {
	once.Do(func() { host = probe() })
	return host
}

func probe() Host {
	h := Host{CPUCores: runtime.NumCPU()}
	sysctlHost(&h)
	h.MacOSVersion = run("sw_vers", "-productVersion")
	h.ComputerName = run("scutil", "--get", "ComputerName")
	h.LocalHostname = run("scutil", "--get", "LocalHostName")
	if h.ComputerName == "" {
		h.ComputerName, _ = os.Hostname()
	}
	if h.LocalHostname == "" {
		h.LocalHostname = strings.TrimSuffix(h.ComputerName, ".local")
	}
	h.GPUWorkingSetBytes = metalWorkingSet()
	if h.GPUWorkingSetBytes <= 0 {
		h.GPUWorkingSetBytes = EstimateWorkingSet(h.MemoryBytes, wiredLimit())
	}
	return h
}

func run(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3e9)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// EstimateWorkingSet approximates Metal's recommended working set when the device can't be queried: an explicit
// iogpu.wired_limit_mb wins, otherwise about two thirds of memory (three quarters above 36 GB).
func EstimateWorkingSet(mem, wired int64) int64 {
	if wired > 0 {
		return wired
	}
	if mem > 36*gib {
		return mem * 3 / 4
	}
	return mem * 2 / 3
}

// GPUBudget is memory minus the larger of 4 GB and 25%, capped at the GPU working set.
func GPUBudget(mem, workingSet int64) int64 {
	reserve := mem / 4
	if reserve < 4*gib {
		reserve = 4 * gib
	}
	b := mem - reserve
	if workingSet > 0 && b > workingSet {
		b = workingSet
	}
	if b < 0 {
		b = 0
	}
	return b
}

// Model fit values (admin ModelFit).
const (
	Fits     = "fits"
	Tight    = "tight"
	TooLarge = "too_large"
)

// Fit classifies a model's ram_bytes against a GPU budget.
func Fit(ramBytes, budget int64) string {
	switch {
	case budget <= 0:
		return TooLarge
	case ramBytes*10 <= budget*8:
		return Fits
	case ramBytes <= budget:
		return Tight
	default:
		return TooLarge
	}
}

// Budget is GPUBudget for this Mac, less the memory other services have reserved.
func Budget() int64 {
	h := Get()
	return BudgetLess(h.MemoryBytes, h.GPUWorkingSetBytes, Reserved())
}

// BudgetLess is GPUBudget for a Mac whose services already use reserved bytes of its memory.
func BudgetLess(mem, workingSet, reserved int64) int64 {
	b := GPUBudget(mem, workingSet)
	if reserved <= 0 {
		return b
	}
	if left := GPUBudget(mem, 0) - reserved; left < b {
		b = left
	}
	return max(b, 0)
}

var (
	resMu    sync.Mutex
	reserved = map[string]int64{}
)

// Reserve records that a service such as Immich needs n bytes of memory while it is on, so models are sized to fit
// beside it. Zero clears the reservation.
func Reserve(service string, n int64) {
	resMu.Lock()
	defer resMu.Unlock()
	if n <= 0 {
		delete(reserved, service)
		return
	}
	reserved[service] = n
}

// Reserved is the memory services have reserved.
func Reserved() int64 {
	resMu.Lock()
	defer resMu.Unlock()
	var n int64
	for _, v := range reserved {
		n += v
	}
	return n
}
