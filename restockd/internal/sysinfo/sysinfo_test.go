package sysinfo

import (
	"runtime"
	"testing"
)

func TestGPUBudgetAndFit(t *testing.T) {
	cases := []struct {
		mem, ws, want int64
	}{
		{8 * gib, 0, 4 * gib},            // 4 GB reserve beats 25%
		{24 * gib, 16 * gib, 16 * gib},   // 25% reserve gives 18 GB, capped by working set
		{64 * gib, 48 * gib, 48 * gib},   // 25% reserve gives 48 GB
		{128 * gib, 120 * gib, 96 * gib}, // 25% reserve gives 96 GB
		{2 * gib, 0, 0},                  // never negative
	}
	for _, c := range cases {
		if got := GPUBudget(c.mem, c.ws); got != c.want {
			t.Errorf("GPUBudget(%d, %d) = %d, want %d", c.mem/gib, c.ws/gib, got/gib, c.want/gib)
		}
	}
	b := 10 * gib
	for ram, want := range map[int64]string{8 * gib: Fits, 9 * gib: Tight, 10 * gib: Tight, 11 * gib: TooLarge} {
		if got := Fit(ram, b); got != want {
			t.Errorf("Fit(%d GB) = %s, want %s", ram/gib, got, want)
		}
	}
	if EstimateWorkingSet(24*gib, 0) != 16*gib || EstimateWorkingSet(64*gib, 0) != 48*gib || EstimateWorkingSet(24*gib, 20*gib) != 20*gib {
		t.Error("EstimateWorkingSet")
	}
}

func TestGet(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("host probing is macOS-only")
	}
	h := Get()
	if h.MemoryBytes <= 0 || h.GPUWorkingSetBytes <= 0 {
		t.Fatalf("%+v", h)
	}
	t.Logf("%+v budget=%d", h, Budget())
}
