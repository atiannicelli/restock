//go:build !darwin

package volumes

import (
	"context"
	"errors"
)

// Filesystem is only known on macOS; elsewhere restockd just builds and checks catalogs.
func Filesystem(string) string { return "unknown" }

// SystemDiscoverer needs macOS's mount table and diskutil.
type SystemDiscoverer struct{}

func (*SystemDiscoverer) Discover(context.Context) ([]Info, error) { return nil, errors.ErrUnsupported }
