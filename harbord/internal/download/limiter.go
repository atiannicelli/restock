package download

import (
	"context"
	"io"
	"sync"

	"golang.org/x/time/rate"
)

// limiterChunk is the largest read a limited reader makes, so a token request never exceeds the bucket.
const limiterChunk = 16 << 10

// Limiter caps the combined speed of every download that shares it. It is safe for concurrent use and its limit can
// change while downloads run.
type Limiter struct {
	mu  sync.Mutex
	bps int64
	lim *rate.Limiter
}

// Shared is the limiter all downloads use unless told otherwise.
var Shared = NewLimiter(0)

// NewLimiter returns a limiter for bytesPerSecond (0 = unlimited).
func NewLimiter(bytesPerSecond int64) *Limiter {
	l := &Limiter{lim: rate.NewLimiter(rate.Inf, limiterChunk)}
	l.SetLimit(bytesPerSecond)
	return l
}

// SetLimit changes the limit in bytes per second (0 = unlimited).
func (l *Limiter) SetLimit(bytesPerSecond int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if bytesPerSecond < 0 {
		bytesPerSecond = 0
	}
	l.bps = bytesPerSecond
	if bytesPerSecond == 0 {
		l.lim.SetLimit(rate.Inf)
		l.lim.SetBurst(limiterChunk)
		return
	}
	l.lim.SetBurst(int(max(limiterChunk, bytesPerSecond/8)))
	l.lim.SetLimit(rate.Limit(bytesPerSecond))
}

// Limit returns the limit in bytes per second (0 = unlimited).
func (l *Limiter) Limit() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bps
}

// Reader wraps r so reads from it count against the limit.
func (l *Limiter) Reader(ctx context.Context, r io.Reader) io.Reader {
	if l == nil {
		return r
	}
	return &limitedReader{ctx: ctx, r: r, l: l}
}

type limitedReader struct {
	ctx context.Context
	r   io.Reader
	l   *Limiter
}

func (r *limitedReader) Read(p []byte) (int, error) {
	if len(p) > limiterChunk {
		p = p[:limiterChunk]
	}
	n, err := r.r.Read(p)
	if n > 0 && r.l.lim.Limit() != rate.Inf {
		if werr := r.l.lim.WaitN(r.ctx, n); werr != nil && err == nil {
			err = werr
		}
	}
	return n, err
}
