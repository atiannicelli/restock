//go:build !darwin || !cgo

package sysinfo

func metalWorkingSet() int64 { return 0 }
