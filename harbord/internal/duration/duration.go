// Package duration parses the ISO 8601 durations used by schedules (P1W, PT6H, P1M, P1DT12H).
package duration

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Duration is an ISO 8601 duration split into calendar and clock parts.
type Duration struct {
	Years, Months, Weeks, Days int
	Hours, Minutes, Seconds    int
}

// Parse reads an ISO 8601 duration matching the admin contract's Duration pattern.
func Parse(s string) (Duration, error) {
	var d Duration
	bad := func() (Duration, error) { return Duration{}, fmt.Errorf("invalid ISO 8601 duration %q", s) }
	if len(s) < 3 || s[0] != 'P' {
		return bad()
	}
	date, clock, hasT := strings.Cut(s[1:], "T")
	if hasT && clock == "" {
		return bad()
	}
	parts := func(in, units string, set func(unit byte, n int)) bool {
		last := -1
		for in != "" {
			i := 0
			for i < len(in) && in[i] >= '0' && in[i] <= '9' {
				i++
			}
			if i == 0 || i == len(in) {
				return false
			}
			n, err := strconv.Atoi(in[:i])
			if err != nil {
				return false
			}
			pos := strings.IndexByte(units, in[i])
			if pos <= last {
				return false
			}
			last = pos
			set(in[i], n)
			in = in[i+1:]
		}
		return true
	}
	dateOK := parts(date, "YMWD", func(u byte, n int) {
		switch u {
		case 'Y':
			d.Years = n
		case 'M':
			d.Months = n
		case 'W':
			d.Weeks = n
		case 'D':
			d.Days = n
		}
	})
	clockOK := parts(clock, "HMS", func(u byte, n int) {
		switch u {
		case 'H':
			d.Hours = n
		case 'M':
			d.Minutes = n
		case 'S':
			d.Seconds = n
		}
	})
	if !dateOK || !clockOK {
		return bad()
	}
	return d, nil
}

// MustParse is Parse that panics, for constants.
func MustParse(s string) Duration {
	d, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// IsZero reports whether every part is zero.
func (d Duration) IsZero() bool { return d == Duration{} }

// AddTo adds d to t, using calendar arithmetic for years, months, weeks and days.
func (d Duration) AddTo(t time.Time) time.Time {
	return t.AddDate(d.Years, d.Months, d.Weeks*7+d.Days).Add(d.clock())
}

func (d Duration) clock() time.Duration {
	return time.Duration(d.Hours)*time.Hour + time.Duration(d.Minutes)*time.Minute + time.Duration(d.Seconds)*time.Second
}

// Approx converts d to a fixed length, counting a year as 365 days and a month as 30 days.
func (d Duration) Approx() time.Duration {
	days := d.Years*365 + d.Months*30 + d.Weeks*7 + d.Days
	return time.Duration(days)*24*time.Hour + d.clock()
}

// String formats d in ISO 8601.
func (d Duration) String() string {
	var b strings.Builder
	b.WriteByte('P')
	put := func(n int, u byte) {
		if n > 0 {
			b.WriteString(strconv.Itoa(n))
			b.WriteByte(u)
		}
	}
	put(d.Years, 'Y')
	put(d.Months, 'M')
	put(d.Weeks, 'W')
	put(d.Days, 'D')
	if d.clock() > 0 {
		b.WriteByte('T')
		put(d.Hours, 'H')
		put(d.Minutes, 'M')
		put(d.Seconds, 'S')
	}
	if b.Len() == 1 {
		return "PT0S"
	}
	return b.String()
}
