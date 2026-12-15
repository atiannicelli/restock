// Package ids makes the prefixed ULID identifiers the APIs use (stk_, job_, pln_, alr_, doc_, rdy_, ses_, msg_, per_).
package ids

import (
	"crypto/rand"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

const (
	Stock     = "stk_"
	Job       = "job_"
	Plan      = "pln_"
	Alert     = "alr_"
	Document  = "doc_"
	Readiness = "rdy_"
	Session   = "ses_"
	Message   = "msg_"
	Change    = "chg_"
	Person    = "per_"
)

var (
	mu      sync.Mutex
	entropy = ulid.Monotonic(rand.Reader, 0)
)

// New returns prefix followed by a new ULID.
func New(prefix string) string {
	mu.Lock()
	defer mu.Unlock()
	return prefix + ulid.MustNew(ulid.Timestamp(time.Now()), entropy).String()
}

// Valid reports whether id is prefix followed by a well-formed ULID.
func Valid(prefix, id string) bool {
	if !strings.HasPrefix(id, prefix) {
		return false
	}
	_, err := ulid.ParseStrict(id[len(prefix):])
	return err == nil
}
