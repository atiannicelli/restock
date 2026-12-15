//go:build !darwin

package docks

import (
	"context"
	"errors"
)

// Filesystem is only known on macOS; elsewhere harbord just builds and checks manifests.
func Filesystem(string) string { return "unknown" }

// SystemDiscoverer needs macOS's mount table and diskutil.
type SystemDiscoverer struct{}

func (*SystemDiscoverer) Discover(context.Context) ([]Info, error) { return nil, errors.ErrUnsupported }
