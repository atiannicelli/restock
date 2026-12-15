package preflight

import (
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

const GB = 1_000_000_000

func ratio(f float64) *float64 { return &f }

func TestSizes(t *testing.T) {
	zim := catalog.Size{}
	built := catalog.Size{StoredRatio: ratio(1.5), WorkRatio: ratio(2), OverheadBytes: 100}
	tests := []struct {
		name               string
		size               catalog.Size
		download           int64
		stored, transient  int64
		downloadFromStored int64
	}{
		{"defaults keep the download as is", zim, 10 * GB, 10 * GB, 10 * GB, 10 * GB},
		{"ratios and overhead", built, 1000, 1600, 3000, 1000},
		{"zero download", built, 0, 100, 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Stored(tc.size, tc.download); got != tc.stored {
				t.Errorf("Stored = %d, want %d", got, tc.stored)
			}
			if got := Transient(tc.size, tc.download); got != tc.transient {
				t.Errorf("Transient = %d, want %d", got, tc.transient)
			}
			if got := DownloadFromStored(tc.size, tc.stored); got != tc.downloadFromStored {
				t.Errorf("DownloadFromStored = %d, want %d", got, tc.downloadFromStored)
			}
		})
	}
}

func TestReplacementTransient(t *testing.T) {
	tests := []struct {
		name                   string
		old, new, newTransient int64
		want                   int64
	}{
		{"growing: old copy is covered by the new stored size", 10, 12, 12, 12},
		{"shrinking: the rest of the old copy stays live", 10, 4, 4, 10},
		{"first stock", 0, 5, 7, 7},
	}
	for _, tc := range tests {
		if got := ReplacementTransient(tc.old, tc.new, tc.newTransient); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestFitStatus(t *testing.T) {
	tests := []struct {
		headroom, steady int64
		want             string
	}{
		{-1, 100, Red},
		{0, 100, Amber},
		{9, 100, Amber},
		{10, 100, Green},
		{0, 0, Green},
	}
	for _, tc := range tests {
		if got := FitStatus(tc.headroom, tc.steady); got != tc.want {
			t.Errorf("FitStatus(%d, %d) = %s, want %s", tc.headroom, tc.steady, got, tc.want)
		}
	}
	if Worse(Green, Amber) != Amber || Worse(Red, Amber) != Red || Worse(Unknown, Green) != Unknown {
		t.Error("Worse ranks green < unknown < amber < red")
	}
}

func TestReserve(t *testing.T) {
	tests := []struct {
		name     string
		capacity int64
		override *int64
		want     int64
	}{
		{"small drive keeps 20 GB", 100 * GB, nil, 20 * GB},
		{"large drive keeps 10%", 4000 * GB, nil, 400 * GB},
		{"override wins", 4000 * GB, func() *int64 { v := int64(5 * GB); return &v }(), 5 * GB},
	}
	for _, tc := range tests {
		if got := volumes.ReserveBytes(tc.capacity, 10, 20*GB, tc.override); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestFigures(t *testing.T) {
	vol := VolumeInput{ID: "v1", Name: "HarborA", CapacityBytes: 1000 * GB, FreeBytes: 300 * GB, RestockUsedBytes: 500 * GB, ReserveBytes: 100 * GB}
	tests := []struct {
		name                          string
		fps                           []Footprint
		steady, before, overhead, ext int64
		peakFrom                      string
		fit                           string
	}{
		{
			name: "existing stock only",
			fps: []Footprint{
				{StockID: "s1", Category: "reference", StoredBefore: 400 * GB, StoredAfter: 400 * GB, Transient: 400 * GB},
				{StockID: "s2", Category: "maps", StoredBefore: 90 * GB, StoredAfter: 90 * GB, Transient: 90 * GB},
				{StockID: "rt", Category: RuntimeCategory, StoredBefore: 10 * GB, StoredAfter: 10 * GB, Transient: 10 * GB},
			},
			steady: 490 * GB, before: 490 * GB, overhead: 10 * GB, ext: 400 * GB, peakFrom: "s1",
			// available 800, need 490+10+400+100 = 1000
			fit: Red,
		},
		{
			name: "a removal frees space and the peak",
			fps: []Footprint{
				{StockID: "s1", ChangeID: "c1", Category: "reference", StoredBefore: 400 * GB},
				{StockID: "s2", Category: "maps", StoredBefore: 90 * GB, StoredAfter: 90 * GB, Transient: 90 * GB},
			},
			steady: 90 * GB, before: 490 * GB, ext: 90 * GB, peakFrom: "s2",
			fit: Green,
		},
		{
			name: "an add counts its stored size and its next restock",
			fps: []Footprint{
				{StockID: "s2", Category: "maps", StoredBefore: 90 * GB, StoredAfter: 90 * GB, Transient: 90 * GB},
				{ChangeID: "c2", Category: "reference", StoredAfter: 200 * GB, Transient: 200 * GB},
			},
			// need 290 + 200 + 100 = 590 of 800: headroom 210 ≥ 29 → green
			steady: 290 * GB, before: 90 * GB, ext: 200 * GB, peakFrom: "c2",
			fit: Green,
		},
		{
			name: "tight",
			fps: []Footprint{
				{ChangeID: "c3", Category: "reference", StoredAfter: 340 * GB, Transient: 340 * GB},
			},
			// need 340+340+100 = 780 of 800: headroom 20 < 34 → amber
			steady: 340 * GB, ext: 340 * GB, peakFrom: "c3",
			fit: Amber,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vp := Figures(vol, tc.fps)
			if vp.SteadyBytes != tc.steady || vp.SteadyBeforeBytes != tc.before || vp.OverheadBytes != tc.overhead || vp.PeakExtraBytes != tc.ext {
				t.Fatalf("steady %d before %d overhead %d extra %d", vp.SteadyBytes, vp.SteadyBeforeBytes, vp.OverheadBytes, vp.PeakExtraBytes)
			}
			if vp.AvailableBytes != 800*GB {
				t.Errorf("available = %d", vp.AvailableBytes)
			}
			if vp.PeakBytes != tc.steady+tc.overhead+tc.ext {
				t.Errorf("peak = %d", vp.PeakBytes)
			}
			if vp.HeadroomBytes != vp.AvailableBytes-vp.PeakBytes-vp.ReserveBytes {
				t.Errorf("headroom = %d", vp.HeadroomBytes)
			}
			from := vp.PeakExtraFrom.StockID
			if from == "" {
				from = vp.PeakExtraFrom.ChangeID
			}
			if vp.PeakExtraFrom.ChangeID != "" {
				from = vp.PeakExtraFrom.ChangeID
			}
			if from != tc.peakFrom {
				t.Errorf("peak from %+v, want %s", vp.PeakExtraFrom, tc.peakFrom)
			}
			if vp.Fit != tc.fit {
				t.Errorf("fit = %s (headroom %d), want %s", vp.Fit, vp.HeadroomBytes, tc.fit)
			}
		})
	}
}

func TestFiguresByCategory(t *testing.T) {
	vp := Figures(VolumeInput{ID: "v"}, []Footprint{
		{Category: "maps", StoredAfter: 5},
		{Category: "reference", StoredAfter: 7},
		{Category: "reference", StoredAfter: 1},
		{Category: "maps", StoredBefore: 9},
	})
	if len(vp.ByCategory) != 2 {
		t.Fatalf("by category = %+v", vp.ByCategory)
	}
	got := map[string][2]int64{}
	for _, c := range vp.ByCategory {
		got[c.Category] = [2]int64{c.Bytes, int64(c.Count)}
	}
	if got["reference"] != [2]int64{8, 2} || got["maps"] != [2]int64{5, 1} {
		t.Errorf("by category = %+v", got)
	}
}

func TestEstimateSeconds(t *testing.T) {
	if EstimateSeconds(GB, 0) != nil {
		t.Error("unknown speed has no estimate")
	}
	if s := EstimateSeconds(GB, 100_000_000); s == nil || *s != 10 {
		t.Errorf("1 GB at 100 MB/s = %v, want 10 s", s)
	}
	if s := EstimateSeconds(1, 1000); *s != 1 {
		t.Errorf("rounds up, got %d", *s)
	}
}

func TestModelFit(t *testing.T) {
	budget := int64(16 * GB)
	tests := []struct {
		ram  int64
		want string
	}{
		{4 * GB, "fits"},
		{14 * GB, "tight"},
		{20 * GB, "too_large"},
	}
	for _, tc := range tests {
		if got := ModelFit(tc.ram, budget); got != tc.want {
			t.Errorf("ModelFit(%d) = %s, want %s", tc.ram, got, tc.want)
		}
	}
}

func TestRecheckSpace(t *testing.T) {
	tests := []struct {
		name  string
		in    RecheckInput
		ok    bool
		short int64
	}{
		{"fits", RecheckInput{FreeBytes: 100 * GB, ReserveBytes: 20 * GB, NewStored: 30 * GB, NewTransient: 30 * GB}, true, 0},
		{"reserve is kept", RecheckInput{FreeBytes: 45 * GB, ReserveBytes: 20 * GB, NewStored: 30 * GB, NewTransient: 30 * GB}, false, 5 * GB},
		{"work space counts", RecheckInput{FreeBytes: 100 * GB, ReserveBytes: 20 * GB, NewStored: 30 * GB, NewTransient: 90 * GB}, false, 10 * GB},
		{"other jobs in flight", RecheckInput{FreeBytes: 100 * GB, ReserveBytes: 20 * GB, InflightBytes: 60 * GB, NewStored: 30 * GB, NewTransient: 30 * GB}, false, 10 * GB},
	}
	for _, tc := range tests {
		r := RecheckSpace(tc.in)
		if r.OK != tc.ok || r.ShortBytes != tc.short {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	tests := map[int64]string{0: "0 B", 999: "999 B", 12_400_000_000: "12.4 GB", 250_000_000_000: "250 GB", -1_500_000: "-1.5 MB"}
	for n, want := range tests {
		if got := FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
