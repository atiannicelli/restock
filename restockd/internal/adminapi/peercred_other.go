//go:build !darwin

package adminapi

import "errors"

// Without peer credentials, allowed refuses every peer whenever a group is configured.
func peerCred(int) peer {
	return peer{err: errors.ErrUnsupported}
}
