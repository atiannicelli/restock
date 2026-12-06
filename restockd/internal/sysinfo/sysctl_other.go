//go:build !darwin

package sysinfo

// Host facts come from macOS sysctls; elsewhere restockd just builds and checks catalogs.
func sysctlHost(*Host) {}

func wiredLimit() int64 { return 0 }
