package maps

import (
	"net/http"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Info is the portal's MapsInfo schema.
type Info struct {
	Available    bool        `json:"available"`
	Reason       *string     `json:"reason"`
	Styles       []StyleRef  `json:"styles"`
	DefaultStyle *string     `json:"default_style"`
	Overview     *MapSource  `json:"overview"`
	Regions      []MapSource `json:"regions"`
	View         View        `json:"view"`
	Bounds       *[4]float64 `json:"bounds"`
	Attribution  []string    `json:"attribution"`
	Search       SearchInfo  `json:"search"`
	// Terrain is Phase 2; always null.
	Terrain *struct{} `json:"terrain"`
}

// StyleRef is the portal's MapStyle schema.
type StyleRef struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Default bool   `json:"default"`
}

// View is where the map opens.
type View struct {
	Center Location `json:"center"`
	Zoom   float64  `json:"zoom"`
}

// Location is the portal's Location schema.
type Location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// MapSource is the portal's MapSource schema: a stowed world overview or regional map.
type MapSource struct {
	StoreID          string       `json:"store_id"`
	SupplyID         string       `json:"supply_id"`
	Kind             string       `json:"kind"`
	Name             string       `json:"name"`
	BBox             [4]float64   `json:"bbox"`
	MinZoom          int          `json:"min_zoom"`
	MaxZoom          int          `json:"max_zoom"`
	Release          string       `json:"release"`
	Themes           []string     `json:"themes"`
	Files            []SourceFile `json:"files"`
	State            string       `json:"state"`
	LastResuppliedAt *time.Time   `json:"last_resupplied_at"`
}

// SourceFile is one theme archive of a MapSource.
type SourceFile struct {
	Theme string `json:"theme"`
	URL   string `json:"url"`
	Bytes int64  `json:"bytes"`
}

// SearchInfo is MapsInfo.search: what the place search index can answer.
type SearchInfo struct {
	Available bool    `json:"available"`
	Reason    *string `json:"reason"`
	Places    bool    `json:"places"`
	Addresses bool    `json:"addresses"`
	Divisions bool    `json:"divisions"`
	Release   *string `json:"release"`
}

func unavailable(reason string) *problem.Error {
	detail := "No maps are stowed"
	if reason == "dock_offline" {
		detail = "The docks holding the maps are offline"
	}
	return problem.New(http.StatusServiceUnavailable, "section_unavailable", detail).
		With("section", "maps").With("reason", reason)
}
