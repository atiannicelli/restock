//go:build !darwin

package sysinfo

// Host facts come from macOS sysctls; elsewhere harbord just builds and checks manifests.
func sysctlHost(*Host) {}

func wiredLimit() int64 { return 0 }
