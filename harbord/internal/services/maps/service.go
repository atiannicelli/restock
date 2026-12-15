// Package maps serves stowed Overture PMTiles: it tracks the world overview and regional extracts, builds the
// MapLibre styles the portal draws them with, answers the portal's /maps operations and tells the gateway which file
// is behind each /maps/data and /maps/assets URL.
package maps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// ServiceID is the manifest serve.service of maps.
const ServiceID = "maps"

const (
	// DataPath is the gateway path PMTiles archives are served under: DataPath + "<store_id>/<theme>.pmtiles".
	DataPath = "/maps/data/"
	// AssetsPath is the gateway path the runtime-map-assets fonts and sprites are served under.
	AssetsPath = "/maps/assets/"
)

const (
	adapterOverture = "overture-pmtiles"
	assetsItem      = "runtime-map-assets"
	overviewItem    = "overture-overview"
)

// Options configure the maps service.
type Options struct {
	Config *config.Config
	// Stow returns current store entries, so maps show updating and offline states. Optional.
	Stores func(ctx context.Context) ([]model.StoreEntry, error)
	// Search reports the place search index for GET /maps. Optional: without it search is unavailable.
	Search func(ctx context.Context) SearchInfo
	Log    *slog.Logger
}

// Service is the maps core.Service: Overture overview and region entries, and the runtime-map-assets entry.
type Service struct {
	cfg    *config.Config
	stores func(ctx context.Context) ([]model.StoreEntry, error)
	search func(ctx context.Context) SearchInfo
	log    *slog.Logger

	mu     sync.Mutex
	maps   map[string]*mapEntry
	assets *assetsEntry

	writeMu sync.Mutex
}

type mapEntry struct {
	storeID, supplyID, kind, name, release, dir, attribution string
	bbox                                                     [4]float64
	minZoom, maxZoom                                         int
	files                                                    []mapFile
	lastResupplied                                           *time.Time
	added                                                    time.Time
}

type mapFile struct {
	theme, path string
	bytes       int64
}

type assetsEntry struct {
	storeID, dir string
}

var _ core.Service = (*Service)(nil)

// New returns the maps service.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Service{
		cfg:    o.Config,
		stores: o.Stores,
		search: o.Search,
		log:    o.Log.With("service", ServiceID),
		maps:   map[string]*mapEntry{},
	}
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

func isAssets(sv core.Served) bool {
	return sv.Item != nil && (sv.Item.ID == assetsItem || sv.Item.Category == "runtime")
}

func isOverture(sv core.Served) bool {
	return sv.Item != nil && sv.Item.Source.Adapter == adapterOverture
}

// Activate implements core.Service. It records the entry's PMTiles archives (or the assets folder) and regenerates
// the styles. Entries from other adapters, such as the Phase 2 basemap and terrain, are not served yet.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("maps: activate without a store entry")
	}
	switch {
	case isAssets(sv):
		dir, err := findAssets(sv.Dir)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.assets = &assetsEntry{storeID: sv.Entry.ID, dir: dir}
		s.mu.Unlock()
	case isOverture(sv):
		e, err := s.load(sv)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.maps[e.storeID] = e
		s.mu.Unlock()
	default:
		s.log.Info("maps: not serving this kind of map yet", "store_id", sv.Entry.ID, "item", supplyID(sv))
		return nil
	}
	s.writeStyles(ctx)
	return nil
}

// Deactivate implements core.Service.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	s.mu.Lock()
	_, had := s.maps[sv.Entry.ID]
	delete(s.maps, sv.Entry.ID)
	if s.assets != nil && s.assets.storeID == sv.Entry.ID {
		s.assets, had = nil, true
	}
	s.mu.Unlock()
	if had {
		s.writeStyles(ctx)
	}
	return nil
}

// Health implements core.Service: every archive must be a readable PMTiles v3 file, and the assets must have the
// fonts and sprites styles point at.
func (s *Service) Health(_ context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("maps: health without a store entry")
	}
	switch {
	case isAssets(sv):
		s.mu.Lock()
		a := s.assets
		s.mu.Unlock()
		if a == nil || a.storeID != sv.Entry.ID {
			return fmt.Errorf("maps: %s is not active", sv.Entry.ID)
		}
		return checkAssets(a.dir)
	case isOverture(sv):
		s.mu.Lock()
		e := s.maps[sv.Entry.ID]
		s.mu.Unlock()
		if e == nil {
			return fmt.Errorf("maps: %s is not active", sv.Entry.ID)
		}
		for _, f := range e.files {
			if _, err := readHeader(f.path); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

// Refresh rewrites the style files, for example after a dock comes back.
func (s *Service) Refresh(ctx context.Context) { s.writeStyles(ctx) }

func supplyID(sv core.Served) string {
	if sv.Item != nil {
		return sv.Item.ID
	}
	return sv.Entry.SupplyID
}

// load reads an Overture entry's archives: one <theme>.pmtiles per theme.
func (s *Service) load(sv core.Served) (*mapEntry, error) {
	names := sv.Files
	if len(names) == 0 {
		des, err := os.ReadDir(sv.Dir)
		if err != nil {
			return nil, err
		}
		for _, d := range des {
			names = append(names, d.Name())
		}
	}
	e := &mapEntry{
		storeID: sv.Entry.ID, supplyID: supplyID(sv), dir: sv.Dir, kind: kindOf(sv), release: releaseOf(sv.Entry),
		lastResupplied: sv.Entry.LastResuppliedAt, added: sv.Entry.AddedAt, attribution: sv.Item.Attribution,
		minZoom: 99,
	}
	var boxes [][4]float64
	for _, name := range names {
		theme, ok := strings.CutSuffix(name, ".pmtiles")
		if !ok || strings.ContainsRune(theme, '/') || !isTheme(theme) {
			continue
		}
		p := filepath.Join(sv.Dir, name)
		h, err := readHeader(p)
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		e.files = append(e.files, mapFile{theme: theme, path: p, bytes: st.Size()})
		e.minZoom, e.maxZoom = min(e.minZoom, h.MinZoom), max(e.maxZoom, h.MaxZoom)
		if validBBox(h.Bounds) {
			boxes = append(boxes, h.Bounds)
		}
	}
	if len(e.files) == 0 {
		return nil, fmt.Errorf("maps: %s: %w: no theme archives in %s", sv.Entry.ID, core.ErrFormat, sv.Dir)
	}
	slices.SortFunc(e.files, func(a, b mapFile) int { return strings.Compare(a.theme, b.theme) })
	e.bbox = worldBBox
	if len(boxes) > 0 {
		e.bbox = unionBBox(boxes)
	}
	if e.kind == "overview" {
		e.name = "World"
	} else {
		e.name = cmp.Or(deref(sv.Entry.Label), sv.Entry.Title, sv.Item.Title)
		if r, ok := sv.Entry.Params.Region(); ok {
			e.name = cmp.Or(r.Name, e.name)
			if validBBox(r.BBox) {
				e.bbox = r.BBox
			}
		}
	}
	return e, nil
}

var worldBBox = [4]float64{-180, -85.0511, 180, 85.0511}

func validBBox(b [4]float64) bool {
	return b != [4]float64{} && b[0] >= -180 && b[2] <= 180 && b[1] >= -90 && b[3] <= 90 && b[1] <= b[3]
}

// kindOf is "overview" for a global extent and "region" otherwise.
func kindOf(sv core.Served) string {
	if raw, err := sv.Item.ResolvedSource(sv.Entry.Variant); err == nil {
		var c struct {
			Extent string `json:"extent"`
		}
		if json.Unmarshal(raw, &c) == nil && c.Extent != "" {
			if c.Extent == "global" {
				return "overview"
			}
			return "region"
		}
	}
	if sv.Item.ID == overviewItem {
		return "overview"
	}
	return "region"
}

func releaseOf(e *model.StoreEntry) string {
	m := e.Internal.Meta
	return cmp.Or(m["overture_release"], m["release"], deref(e.Version), "unknown")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// findAssets finds the folder holding fonts/ in an unpacked basemaps-assets tarball: the version folder itself or the
// basemaps-assets-<sha>/ folder inside it.
func findAssets(root string) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if strings.Count(strings.TrimPrefix(p, root), string(filepath.Separator)) > 2 {
			return filepath.SkipDir
		}
		if d.Name() == "fonts" && p != root {
			found = filepath.Dir(p)
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", fmt.Errorf("maps: %w: no fonts folder in %s", core.ErrFormat, root)
	}
	return found, nil
}

func checkAssets(dir string) error {
	for _, p := range []string{"fonts/Noto Sans Regular/0-255.pbf", "sprites/v4/light.json", "sprites/v4/dark.json"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			return fmt.Errorf("maps: assets: %w", err)
		}
	}
	return nil
}

// glyphFonts maps the style's faces to the font stacks the assets have (basemaps-assets has no bold, so bold text
// uses Medium).
func glyphFonts(dir string) fonts {
	pick := func(names ...string) arr {
		for _, n := range names {
			if st, err := os.Stat(filepath.Join(dir, "fonts", n)); err == nil && st.IsDir() {
				return arr{n}
			}
		}
		return arr{"Noto Sans Regular"}
	}
	return fonts{pick("Noto Sans Regular"), pick("Noto Sans Bold", "Noto Sans Medium"), pick("Noto Sans Italic")}
}

// MapFile resolves /maps/data/{store_id}/{theme}.pmtiles to the active version's archive, for the gateway.
func (s *Service) MapFile(storeID, theme string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.maps[storeID]; e != nil {
		for _, f := range e.files {
			if f.theme == theme {
				return f.path, true
			}
		}
	}
	return "", false
}

// AssetsDir is the folder behind /maps/assets/ (holding fonts/ and sprites/), or "" when runtime-map-assets isn't
// stowed or its dock is offline. For the gateway.
func (s *Service) AssetsDir() string {
	s.mu.Lock()
	a := s.assets
	s.mu.Unlock()
	if a == nil {
		return ""
	}
	if st, err := os.Stat(filepath.Join(a.dir, "fonts")); err != nil || !st.IsDir() {
		return ""
	}
	return a.dir
}

// snapshot is the served maps with their current states.
type snapshot struct {
	overview *MapSource
	regions  []MapSource
	attrib   []string
	// stowed counts the Overture entries; visible counts those that can serve.
	stowed, visible int
	glyphs          *fonts
}

func (s *Service) snapshot(ctx context.Context) snapshot {
	s.mu.Lock()
	entries := make([]*mapEntry, 0, len(s.maps))
	for _, e := range s.maps {
		entries = append(entries, e)
	}
	assets := s.assets
	s.mu.Unlock()
	slices.SortFunc(entries, func(a, b *mapEntry) int {
		return cmp.Or(a.added.Compare(b.added), strings.Compare(a.storeID, b.storeID))
	})
	states := map[string]string{}
	if s.stores != nil {
		if es, err := s.stores(ctx); err == nil {
			for _, e := range es {
				states[e.ID] = e.State
			}
		}
	}
	var out snapshot
	out.stowed = len(entries)
	for _, e := range entries {
		src := e.source(states[e.storeID])
		if src.State != model.StoreOffline {
			out.visible++
			if !slices.Contains(out.attrib, e.attribution) && e.attribution != "" {
				out.attrib = append(out.attrib, e.attribution)
			}
		}
		if e.kind == "overview" {
			// One overview is drawn; prefer one that can serve.
			if out.overview == nil || (out.overview.State == model.StoreOffline && src.State != model.StoreOffline) {
				out.overview = &src
			}
			continue
		}
		out.regions = append(out.regions, src)
	}
	if assets != nil && states[assets.storeID] != model.StoreOffline && checkAssets(assets.dir) == nil {
		f := glyphFonts(assets.dir)
		out.glyphs = &f
	}
	// Drop lines another line already says, such as the overview's shorter Overture credit.
	out.attrib = slices.DeleteFunc(slices.Clone(out.attrib), func(a string) bool {
		return slices.ContainsFunc(out.attrib, func(b string) bool { return b != a && strings.Contains(b, a) })
	})
	if len(out.attrib) == 0 {
		out.attrib = []string{"© OpenStreetMap contributors", "Overture Maps Foundation"}
	}
	return out
}

func (e *mapEntry) source(storeState string) MapSource {
	state := model.StoreReady
	switch storeState {
	case model.StoreUpdating:
		state = model.StoreUpdating
	case model.StoreOffline:
		state = model.StoreOffline
	}
	src := MapSource{
		StoreID: e.storeID, SupplyID: e.supplyID, Kind: e.kind, Name: e.name, BBox: e.bbox, MinZoom: e.minZoom,
		MaxZoom: e.maxZoom, Release: e.release, Themes: []string{}, Files: []SourceFile{}, State: state,
		LastResuppliedAt: e.lastResupplied,
	}
	for _, f := range e.files {
		if _, err := os.Stat(f.path); err != nil {
			src.State = model.StoreOffline
		}
		src.Themes = append(src.Themes, f.theme)
		src.Files = append(src.Files, SourceFile{Theme: f.theme, URL: DataPath + e.storeID + "/" + f.theme + ".pmtiles", Bytes: f.bytes})
	}
	return src
}

// unavailableReason is why maps can't serve, or "" when they can.
func (sn snapshot) unavailableReason() string {
	switch {
	case sn.stowed == 0:
		return "not_stowed"
	case sn.visible == 0:
		return "dock_offline"
	}
	return ""
}

// SectionState reports whether maps can serve, for the portal's section list. reason is an UnavailableReason.
func (s *Service) SectionState(ctx context.Context, _ []model.StoreEntry) (bool, string) {
	r := s.snapshot(ctx).unavailableReason()
	return r == "", r
}

// Info is the portal's MapsInfo. prefix is the portal API prefix the style URLs go under (for example "/api/v1").
func (s *Service) Info(ctx context.Context, prefix string) Info {
	sn := s.snapshot(ctx)
	info := Info{
		Styles: []StyleRef{}, Overview: sn.overview, Regions: sn.regions, Attribution: sn.attrib,
		View: View{Center: Location{Lat: 20, Lon: 0}, Zoom: 1},
	}
	if info.Regions == nil {
		info.Regions = []MapSource{}
	}
	if r := sn.unavailableReason(); r != "" {
		info.Reason = &r
	} else {
		info.Available = true
		for i, id := range StyleIDs {
			info.Styles = append(info.Styles, StyleRef{ID: id, Title: styleTitles[id], URL: prefix + "/maps/styles/" + id + ".json", Default: i == 0})
		}
		def := StyleIDs[0]
		info.DefaultStyle = &def
	}
	var boxes [][4]float64
	for _, r := range sn.regions {
		boxes = append(boxes, r.BBox)
	}
	if len(boxes) > 0 {
		b := unionBBox(boxes)
		info.Bounds = &b
		first := sn.regions[0]
		for _, r := range sn.regions {
			if r.State != model.StoreOffline {
				first = r
				break
			}
		}
		info.View = View{Center: bboxCenter(first.BBox), Zoom: fitZoom(first.BBox)}
	}
	if s.search != nil {
		info.Search = s.search(ctx)
	} else {
		r := "not_stowed"
		if info.Available {
			r = "no_search_index"
		}
		info.Search = SearchInfo{Reason: &r}
	}
	return info
}

// Style builds style id for clients reaching the gateway at origin (for example "http://harbor.local"). ok is
// false for an unknown style; err is a section_unavailable problem when no map can serve.
func (s *Service) Style(ctx context.Context, id, origin string) (style map[string]any, ok bool, err error) {
	if _, known := paletteFor(id); !known {
		return nil, false, nil
	}
	sn := s.snapshot(ctx)
	if r := sn.unavailableReason(); r != "" {
		return nil, true, unavailable(r)
	}
	st, err := buildStyle(id, styleInput{overview: sn.overview, regions: sn.regions, origin: origin, glyphs: sn.glyphs})
	return st, true, err
}

// writeStyles writes each style to Config.MapStylesDir() with root-relative URLs, for inspection and for clients
// that read them from disk.
func (s *Service) writeStyles(ctx context.Context) {
	if s.cfg == nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	dir := s.cfg.MapStylesDir()
	sn := s.snapshot(ctx)
	for _, id := range StyleIDs {
		p := filepath.Join(dir, id+".json")
		if sn.unavailableReason() != "" {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				s.log.Warn("maps: remove style", "path", p, "err", err)
			}
			continue
		}
		st, err := buildStyle(id, styleInput{overview: sn.overview, regions: sn.regions, glyphs: sn.glyphs})
		if err == nil {
			err = writeJSON(p, st)
		}
		if err != nil {
			s.log.Warn("maps: write style", "path", p, "err", err)
		}
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
