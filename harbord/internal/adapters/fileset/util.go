package fileset

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// CompareVersions orders version strings naturally ("1.10" > "1.9", "2024-06" > "2024-05"), returning -1, 0 or 1.
func CompareVersions(a, b string) int {
	ta, tb := tokens(a), tokens(b)
	for i := 0; i < len(ta) && i < len(tb); i++ {
		x, y := ta[i], tb[i]
		xd, yd := isDigits(x), isDigits(y)
		switch {
		case xd && yd:
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(x) != len(y) {
				return sign(len(x) - len(y))
			}
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		case xd != yd:
			if xd {
				return 1
			}
			return -1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return sign(len(ta) - len(tb))
}

func tokens(s string) []string {
	var out []string
	start := 0
	for i := 1; i <= len(s); i++ {
		if i == len(s) || unicode.IsDigit(rune(s[i])) != unicode.IsDigit(rune(s[i-1])) {
			out = append(out, s[start:i])
			start = i
		}
	}
	return out
}

func isDigits(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// HashID returns a short stable id for a set of strings (order-insensitive).
func HashID(parts []string) string {
	s := append([]string(nil), parts...)
	sort.Strings(s)
	sum := sha256.Sum256([]byte(strings.Join(s, "\n")))
	return hex.EncodeToString(sum[:8])
}

// Decode unmarshals an adapter config, naming the adapter in errors.
func Decode(req core.Request, adapter string, into any) error {
	if len(req.Config) == 0 {
		return fmt.Errorf("%s: missing source config", adapter)
	}
	if err := json.Unmarshal(req.Config, into); err != nil {
		return fmt.Errorf("%s: bad source config: %w", adapter, err)
	}
	return nil
}

// CheckFunc finds the current version of a request; resolvers use it when they are not given one.
type CheckFunc func(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error)

// SizeOf sums a version's file sizes, probing the files whose size is unknown (with HEAD, or a one-byte range
// request when rangeOnly is set).
func SizeOf(ctx context.Context, env *core.Env, v *core.Version, rangeOnly bool) (*core.Size, error) {
	size := &core.Size{Accuracy: "exact"}
	for _, f := range v.Files {
		b := f.Bytes
		if b < 0 {
			var info *download.Info
			var err error
			if rangeOnly {
				info, err = download.ProbeRange(ctx, env.HTTP, f.URL)
			} else {
				info, err = download.Probe(ctx, env.HTTP, f.URL)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
			if info.Bytes < 0 {
				return nil, fmt.Errorf("%s: the server did not report a size", f.Name)
			}
			b = info.Bytes
		}
		size.DownloadBytes += b
		size.Files = append(size.Files, model.SizeFile{Name: f.Name, Bytes: b, URL: f.URL})
	}
	return size, nil
}

// Resolve returns v, or runs check when v is nil.
func Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version, check CheckFunc) (*core.Version, error) {
	if v != nil {
		return v, nil
	}
	if check == nil {
		return nil, fmt.Errorf("no version to size")
	}
	return check(ctx, env, req)
}
