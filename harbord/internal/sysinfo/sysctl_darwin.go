//go:build darwin

package sysinfo

import "golang.org/x/sys/unix"

func sysctlHost(h *Host) {
	h.Model, _ = unix.Sysctl("hw.model")
	h.Chip, _ = unix.Sysctl("machdep.cpu.brand_string")
	if v, err := unix.SysctlUint64("hw.memsize"); err == nil {
		h.MemoryBytes = int64(v)
	}
}

func wiredLimit() int64 {
	v, err := unix.SysctlUint32("iogpu.wired_limit_mb")
	if err != nil {
		return 0
	}
	return int64(v) << 20
}
