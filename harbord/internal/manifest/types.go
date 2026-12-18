// Package manifest loads, verifies and serves the Snug Harbor manifest: supplies, loadouts and regions.
package manifest

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Supply is one supply (catalog/schema.json).
type Supply struct {
	SchemaVersion  int             `json:"schema_version"`
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Summary        string          `json:"summary"`
	Description    string          `json:"description,omitempty"`
	Category       string          `json:"category"`
	Tags           []string        `json:"tags,omitempty"`
	Phase          string          `json:"phase"`
	Hidden         bool            `json:"hidden,omitempty"`
	Languages      []string        `json:"languages,omitempty"`
	Homepage       string          `json:"homepage,omitempty"`
	Publisher      string          `json:"publisher,omitempty"`
	Source         Source          `json:"source"`
	Variants       []Variant       `json:"variants"`
	DefaultVariant string          `json:"default_variant"`
	Params         []Param         `json:"params,omitempty"`
	Licence        Licence         `json:"licence"`
	SourceCode     *SourceCode     `json:"source_code,omitempty"`
	Attribution    string          `json:"attribution"`
	Size           Size            `json:"size"`
	Schedule       model.Schedule  `json:"schedule"`
	Serve          Serve           `json:"serve"`
	Storage        Storage         `json:"storage"`
	Requires       []string        `json:"requires,omitempty"`
	Model          *Model          `json:"model,omitempty"`
	Credentials    json.RawMessage `json:"credentials,omitempty"`
	Notes          string          `json:"notes,omitempty"`
}

type Source struct {
	Adapter string          `json:"adapter"`
	Config  json.RawMessage `json:"config"`
}

type Variant struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Tier        string          `json:"tier"`
	Summary     string          `json:"summary,omitempty"`
	ApproxBytes int64           `json:"approx_bytes"`
	ApproxNote  string          `json:"approx_note,omitempty"`
	RAMBytes    int64           `json:"ram_bytes,omitempty"`
	Source      json.RawMessage `json:"source,omitempty"`
}

type Param struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
}

type Licence struct {
	SPDX   string `json:"spdx"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Varies bool   `json:"varies,omitempty"`
	Review bool   `json:"review,omitempty"`
	Notes  string `json:"notes,omitempty"`
}

// MaxStowedSourceBytes is the largest source archive Snug Harbor stows next to an supply; larger ones are only linked,
// unless the supply sets stow.
const MaxStowedSourceBytes = 50_000_000

// MaxForcedSourceBytes is the largest source archive Snug Harbor stows for an supply that sets stow.
const MaxForcedSourceBytes = 250_000_000

// SourceDir holds a stowed source archive, inside the version's directory.
const SourceDir = "source"

// SourceCode is where a copyleft supply's source code is published. URL contains {version}, which becomes the stowed
// version.
type SourceCode struct {
	URL         string `json:"url"`
	ApproxBytes int64  `json:"approx_bytes"`
	// Stow asks Snug Harbor to stow an archive larger than MaxStowedSourceBytes, up to MaxForcedSourceBytes. It is for
	// AGPL servers such as Immich, whose users must be able to get the source over the network they use it on.
	Stow bool `json:"stock,omitempty"`
}

// URLFor is the source archive for one version.
func (s *SourceCode) URLFor(version string) string {
	return strings.ReplaceAll(s.URL, "{version}", version)
}

// Stowed reports whether the source archive is small enough to stow with the supply.
func (s *SourceCode) Stowed() bool {
	return s != nil && s.ApproxBytes > 0 && s.ApproxBytes <= s.MaxBytes()
}

// MaxBytes is the largest archive Snug Harbor downloads for the supply.
func (s *SourceCode) MaxBytes() int64 {
	if s != nil && s.Stow {
		return MaxForcedSourceBytes
	}
	return MaxStowedSourceBytes
}

// StowedBytes is what stowing the source archive adds to the download.
func (s *SourceCode) StowedBytes() int64 {
	if !s.Stowed() {
		return 0
	}
	return s.ApproxBytes
}

type Size struct {
	Resolver      string   `json:"resolver"`
	Accuracy      string   `json:"accuracy"`
	StoredRatio   *float64 `json:"stored_ratio,omitempty"`
	WorkRatio     *float64 `json:"work_ratio,omitempty"`
	OverheadBytes int64    `json:"overhead_bytes,omitempty"`
}

// Stored returns the stored size for a download of d bytes.
func (s Size) Stored(d int64) int64 {
	r := 1.0
	if s.StoredRatio != nil {
		r = *s.StoredRatio
	}
	return int64(float64(d)*r) + s.OverheadBytes
}

// Transient returns the temporary space needed while stowing a download of d bytes: the download plus work space.
func (s Size) Transient(d int64) int64 {
	w := 0.0
	if s.WorkRatio != nil {
		w = *s.WorkRatio
	}
	return d + int64(float64(d)*w)
}

type Serve struct {
	Service string `json:"service"`
	Section string `json:"section"`
}

// ShippedServices are serving backends from a later phase that this harbord already has. Their supplies can be stowed
// before the rest of their phase.
var ShippedServices = map[string]bool{"jellyfin": true, "immich": true, "kolibri": true, "runtime": true}

// ServiceShipped reports whether the supply is served by a backend in ShippedServices.
func ServiceShipped(it *Supply) bool { return it != nil && ShippedServices[it.Serve.Service] }

type Storage struct {
	Dir    string `json:"dir"`
	Prefer string `json:"prefer,omitempty"`
}

type Model struct {
	Family        string   `json:"family"`
	Capabilities  []string `json:"capabilities"`
	Roles         []string `json:"roles"`
	ContextLength int      `json:"context_length,omitempty"`
}

// Variant returns the variant with id, or the default variant when id is empty.
func (it *Supply) Variant(id string) (*Variant, error) {
	if id == "" {
		id = it.DefaultVariant
	}
	for i := range it.Variants {
		if it.Variants[i].ID == id {
			return &it.Variants[i], nil
		}
	}
	return nil, fmt.Errorf("supply %s has no variant %q", it.ID, id)
}

// ResolvedSource returns the source config for a variant, with the variant's merge patch applied (RFC 7396).
func (it *Supply) ResolvedSource(variant string) (json.RawMessage, error) {
	v, err := it.Variant(variant)
	if err != nil {
		return nil, err
	}
	if len(v.Source) == 0 {
		return it.Source.Config, nil
	}
	return MergePatch(it.Source.Config, v.Source)
}

// IsCustom reports whether the supply is a user-defined custom cargo.
func (it *Supply) IsCustom() bool { return len(it.ID) > 7 && it.ID[:7] == "custom-" }

// Loadout is a loadout (catalog/loadout.schema.json).
type Loadout struct {
	SchemaVersion int            `json:"schema_version"`
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Summary       string         `json:"summary"`
	Description   string         `json:"description,omitempty"`
	Phase         string         `json:"phase"`
	DriveBytes    int64          `json:"drive_bytes"`
	TargetBytes   int64          `json:"target_bytes"`
	Supplies      []LoadoutEntry `json:"items"`
}

type LoadoutEntry struct {
	Supply   string          `json:"item"`
	Variant  string          `json:"variant,omitempty"`
	Params   map[string]any  `json:"params,omitempty"`
	Schedule *model.Schedule `json:"schedule,omitempty"`
}

// RegionEntry is one region in regions.json. The admin API sends it without Geometry.
type RegionEntry struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Subtype    string     `json:"subtype"` // country | region
	Country    string     `json:"country"`
	ParentName *string    `json:"parent_name"`
	BBox       [4]float64 `json:"bbox"`
	// LocalName is the name in the region's own language, when it differs from Name.
	LocalName  string `json:"local_name,omitempty"`
	ParentID   string `json:"parent_id,omitempty"`
	AdminLevel *int   `json:"admin_level,omitempty"`
	// Geometry is a simplified GeoJSON Polygon or MultiPolygon that contains the region's land area.
	Geometry json.RawMessage `json:"geometry,omitempty"`
}

// File is the published catalog.json.
type File struct {
	SchemaVersion int       `json:"schema_version"`
	Version       string    `json:"version"`
	BuiltAt       time.Time `json:"built_at"`
	Commit        string    `json:"commit,omitempty"`
	Supplies      []Supply  `json:"items"`
	Loadouts      []Loadout `json:"kits"`
}

// RegionsFile is the published regions.json.
type RegionsFile struct {
	SchemaVersion int       `json:"schema_version"`
	Version       string    `json:"version"`
	BuiltAt       time.Time `json:"built_at"`
	// Release is the Overture release the regions were built from.
	Release string `json:"release,omitempty"`
	// License and Attribution are the terms of the Overture divisions data the regions come from.
	License     string        `json:"license,omitempty"`
	Attribution string        `json:"attribution,omitempty"`
	Regions     []RegionEntry `json:"regions"`
}

// VersionLayout is the manifest version format, the UTC build time.
const VersionLayout = "20060102T150405Z"

// Snapshot is an immutable loaded manifest.
type Snapshot struct {
	File     File
	Regions  []RegionEntry
	Source   string // bundled | synced
	supplies map[string]*Supply
	loadouts map[string]*Loadout
}

// NewSnapshot indexes a manifest file.
func NewSnapshot(f File, regions []RegionEntry, source string) *Snapshot {
	s := &Snapshot{File: f, Regions: regions, Source: source, supplies: map[string]*Supply{}, loadouts: map[string]*Loadout{}}
	sort.Slice(s.File.Supplies, func(i, j int) bool { return s.File.Supplies[i].ID < s.File.Supplies[j].ID })
	for i := range s.File.Supplies {
		s.supplies[s.File.Supplies[i].ID] = &s.File.Supplies[i]
	}
	for i := range s.File.Loadouts {
		s.loadouts[s.File.Loadouts[i].ID] = &s.File.Loadouts[i]
	}
	return s
}

func (s *Snapshot) Supply(id string) (*Supply, bool)   { it, ok := s.supplies[id]; return it, ok }
func (s *Snapshot) Loadout(id string) (*Loadout, bool) { k, ok := s.loadouts[id]; return k, ok }
func (s *Snapshot) Supplies() []Supply                 { return s.File.Supplies }
func (s *Snapshot) Loadouts() []Loadout                { return s.File.Loadouts }
func (s *Snapshot) Version() string                    { return s.File.Version }

// Region returns the region entry with id.
func (s *Snapshot) Region(id string) (*RegionEntry, bool) {
	for i := range s.Regions {
		if s.Regions[i].ID == id {
			return &s.Regions[i], true
		}
	}
	return nil, false
}

// RegionParams returns params with the geometry from regions.json filled in when the region parameter names a listed
// region and has no geometry of its own, so extracts are clipped to the region's shape rather than its box.
func (s *Snapshot) RegionParams(params model.Params) model.Params {
	r, ok := params.Region()
	if s == nil || !ok || r.ID == "" || len(r.Geometry) > 0 {
		return params
	}
	e, ok := s.Region(r.ID)
	if !ok || len(e.Geometry) == 0 {
		return params
	}
	out := make(model.Params, len(params))
	for k, v := range params {
		out[k] = v
	}
	r.Geometry = e.Geometry
	out["region"] = r
	return out
}

// WithCustom returns a copy of the snapshot with custom cargo added.
func (s *Snapshot) WithCustom(custom []Supply) *Snapshot {
	f := s.File
	f.Supplies = append(append([]Supply{}, s.File.Supplies...), custom...)
	return NewSnapshot(f, s.Regions, s.Source)
}

// Requires returns the transitive requirements of an supply, dependencies first.
func (s *Snapshot) Requires(id string) []string {
	var out []string
	seen := map[string]bool{id: true}
	var walk func(string)
	walk = func(id string) {
		it, ok := s.supplies[id]
		if !ok {
			return
		}
		for _, r := range it.Requires {
			if !seen[r] {
				seen[r] = true
				walk(r)
				out = append(out, r)
			}
		}
	}
	walk(id)
	return out
}

// CategoryInfo is a manifest category with its display text.
type CategoryInfo struct {
	ID          string
	Title       string
	Description string
}

// Categories lists the manifest categories in display order.
var Categories = []CategoryInfo{
	{"reference", "Reference", "Encyclopedias, dictionaries and how-to wikis."},
	{"medical", "Medical", "First aid, medicine and health references."},
	{"survival", "Survival", "Preparedness, outdoor skills and emergency guides."},
	{"food-agriculture", "Food and farming", "Growing, preserving and cooking food."},
	{"repair-diy", "Repair and DIY", "Fixing, building and maintaining things."},
	{"education", "Education", "Courses, textbooks and lessons."},
	{"books", "Books", "Public-domain and openly licensed books."},
	{"computing", "Computing", "Programming and computing references."},
	{"communications", "Communications", "Radio and off-grid communications."},
	{"language", "Language", "Dictionaries and language learning."},
	{"maps", "Maps", "Offline maps and place search."},
	{"ai", "AI models", "Local language models for Ask."},
	{"media", "Media", "Video and audio collections."},
	{"apps", "Apps", "Self-hosted apps."},
	{"runtime", "Runtimes", "Programs Snug Harbor needs to serve what it stows."},
}
