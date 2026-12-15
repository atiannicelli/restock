package duration

import (
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	ok := map[string]Duration{
		"P1W":            {Weeks: 1},
		"PT6H":           {Hours: 6},
		"P1M":            {Months: 1},
		"P1Y2M3DT4H5M6S": {Years: 1, Months: 2, Days: 3, Hours: 4, Minutes: 5, Seconds: 6},
		"P1DT12H":        {Days: 1, Hours: 12},
		"PT30M":          {Minutes: 30},
		"P0D":            {},
	}
	for in, want := range ok {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "P", "PT", "1W", "P1H", "PW", "P1M1Y", "P1DT", "PT1D", "P-1D", "P1.5D", "p1d"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) succeeded", in)
		}
	}
}

func TestAddToAndApprox(t *testing.T) {
	base := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	if got := MustParse("P1M").AddTo(base); !got.Equal(time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("P1M from Jan 31 = %v", got)
	}
	if got := MustParse("P1WT6H").AddTo(base); !got.Equal(base.Add(7*24*time.Hour + 6*time.Hour)) {
		t.Errorf("P1WT6H = %v", got)
	}
	if got := MustParse("P1Y1M").Approx(); got != 395*24*time.Hour {
		t.Errorf("Approx = %v", got)
	}
	for _, s := range []string{"P1W", "PT6H", "P1Y2M3DT4H5M6S", "PT0S"} {
		if got := MustParse(s).String(); got != s {
			t.Errorf("String(%q) = %q", s, got)
		}
	}
}
