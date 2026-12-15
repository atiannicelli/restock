// Package preflight is the storage planner: it works out how much space a change to the stock list needs on each
// volume before anything downloads, and re-checks that space before every restock.
package preflight

import (
	"fmt"
	"math"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Fit statuses (admin FitStatus).
const (
	Green   = "green"
	Amber   = "amber"
	Red     = "red"
	Unknown = "unknown"
)

// RuntimeCategory is the category whose entries count as volume overhead rather than steady content.
const RuntimeCategory = "runtime"

// Footprint is one stock entry or planned change on a volume, before and after a plan.
type Footprint struct {
	StockID  string
	ChangeID string
	Category string
	// StoredBefore and StoredAfter are the stored bytes on this volume before and after the plan.
	StoredBefore int64
	StoredAfter  int64
	// Transient is the space the entry's next (re)stock needs next to what is stored.
	Transient int64
}

// VolumeInput is what the math needs to know about one volume.
type VolumeInput struct {
	ID               string
	Name             string
	CapacityBytes    int64
	FreeBytes        int64
	RestockUsedBytes int64
	ReserveBytes     int64
}

// Stored is d × stored_ratio + overhead_bytes.
func Stored(size catalog.Size, d int64) int64 { return size.Stored(d) }

// Transient is d + d × work_ratio.
func Transient(size catalog.Size, d int64) int64 { return size.Transient(d) }

// DownloadFromStored inverts Stored, for entries whose download size is no longer known.
func DownloadFromStored(size catalog.Size, stored int64) int64 {
	r := 1.0
	if size.StoredRatio != nil && *size.StoredRatio > 0 {
		r = *size.StoredRatio
	}
	d := float64(stored-size.OverheadBytes) / r
	if d < 0 {
		return 0
	}
	return int64(math.Round(d))
}

// ReplacementTransient is the extra space a change of variant or params needs on top of the new stored size: the new
// download and work space, plus the part of the old copy that stays live until the new one is activated.
func ReplacementTransient(oldStored, newStored, newTransient int64) int64 {
	if oldStored > newStored {
		return newTransient + oldStored - newStored
	}
	return newTransient
}

// FitStatus is red when headroom is negative, amber when it is under 10% of steady, otherwise green.
func FitStatus(headroom, steady int64) string {
	switch {
	case headroom < 0:
		return Red
	case headroom*10 < steady:
		return Amber
	default:
		return Green
	}
}

var fitRank = map[string]int{Green: 0, Unknown: 1, Amber: 2, Red: 3}

// Worse returns the worse of two fit statuses.
func Worse(a, b string) string {
	if fitRank[b] > fitRank[a] {
		return b
	}
	return a
}

// Figures computes the pre-flight figures of one volume after a plan.
func Figures(v VolumeInput, fps []Footprint) model.VolumePlan {
	vp := model.VolumePlan{
		VolumeID: v.ID, Name: v.Name, CapacityBytes: v.CapacityBytes, FreeBytes: v.FreeBytes,
		RestockUsedBytes: v.RestockUsedBytes, ReserveBytes: v.ReserveBytes, ByCategory: []model.CategoryBytes{},
	}
	cats := map[string]*model.CategoryBytes{}
	for _, f := range fps {
		if f.Category == RuntimeCategory {
			vp.OverheadBytes += f.StoredAfter
		} else {
			vp.SteadyBeforeBytes += f.StoredBefore
			vp.SteadyBytes += f.StoredAfter
		}
		if f.Transient > vp.PeakExtraBytes {
			vp.PeakExtraBytes = f.Transient
			vp.PeakExtraFrom = &model.PeakFrom{ChangeID: f.ChangeID, StockID: f.StockID}
		}
		if f.StoredAfter > 0 {
			c := cats[f.Category]
			if c == nil {
				c = &model.CategoryBytes{Category: f.Category}
				cats[f.Category] = c
			}
			c.Bytes += f.StoredAfter
			c.Count++
		}
	}
	vp.PeakBytes = vp.SteadyBytes + vp.OverheadBytes + vp.PeakExtraBytes
	vp.AvailableBytes = v.FreeBytes + v.RestockUsedBytes
	vp.HeadroomBytes = vp.AvailableBytes - (vp.PeakBytes + vp.ReserveBytes)
	vp.Fit = FitStatus(vp.HeadroomBytes, vp.SteadyBytes)
	vp.ByCategory = SortCategories(cats)
	return vp
}

// Need is the space a volume must offer for its figures: peak plus reserve.
func Need(vp model.VolumePlan) int64 { return vp.PeakBytes + vp.ReserveBytes }

// SortCategories orders category totals in catalog display order.
func SortCategories(m map[string]*model.CategoryBytes) []model.CategoryBytes {
	order := map[string]int{}
	for i, c := range catalog.Categories {
		order[c.ID] = i
	}
	out := make([]model.CategoryBytes, 0, len(m))
	for _, c := range m {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, iok := order[out[i].Category]
		oj, jok := order[out[j].Category]
		if iok != jok {
			return iok
		}
		if oi != oj {
			return oi < oj
		}
		return out[i].Category < out[j].Category
	})
	return out
}

// EstimateSeconds is the download time of bytes at bps bytes per second, or nil when the speed is unknown.
func EstimateSeconds(bytes, bps int64) *int64 {
	if bps <= 0 {
		return nil
	}
	s := int64(math.Ceil(float64(bytes) / float64(bps)))
	return &s
}

// ModelFit classifies a model's memory need against the GPU budget (fits, tight or too_large).
func ModelFit(ramBytes, budget int64) string { return sysinfo.Fit(ramBytes, budget) }

// RecheckInput is what a restock's pre-flight knows about its volume and the new version.
type RecheckInput struct {
	FreeBytes    int64
	ReserveBytes int64
	// InflightBytes is space other running jobs on the volume still need.
	InflightBytes int64
	NewStored     int64
	NewTransient  int64
}

// RecheckResult says whether a restock fits next to the live copy.
type RecheckResult struct {
	OK            bool
	DownloadBytes int64
	NeedBytes     int64
	ShortBytes    int64
	Accuracy      string
	Reason        string
}

// RecheckSpace checks that the new version's download and work space fit next to the live copy, keeping the reserve.
func RecheckSpace(in RecheckInput) RecheckResult {
	need := in.NewTransient
	if in.NewStored > need {
		need = in.NewStored
	}
	short := need + in.ReserveBytes + in.InflightBytes - in.FreeBytes
	if short <= 0 {
		return RecheckResult{OK: true, NeedBytes: need}
	}
	return RecheckResult{NeedBytes: need, ShortBytes: short}
}

// FormatBytes renders bytes with decimal units, for example "12.4 GB".
func FormatBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	f := float64(n)
	i := 0
	for math.Abs(f) >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	if math.Abs(f) >= 100 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
