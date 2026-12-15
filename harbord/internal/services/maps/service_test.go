package maps

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

const (
	stkOverview = "stk_01JDX00000000000000000000A"
	stkRegion   = "stk_01JDX00000000000000000000B"
	stkAssets   = "stk_01JDX00000000000000000000C"
	stkBasemap  = "stk_01JDX00000000000000000000D"
)

func writePMTiles(t *testing.T, path string, minZ, maxZ int, b [4]float64) {
	t.Helper()
	h := make([]byte, headerLen+64)
	copy(h, "PMTiles")
	h[7] = 3
	h[100], h[101] = byte(minZ), byte(maxZ)
	for i, v := range b {
		binary.LittleEndian.PutUint32(h[102+4*i:], uint32(int32(math.Round(v*1e7))))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, h, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

type harness struct {
	t     *testing.T
	s     *Service
	mux   *http.ServeMux
	cfg   *config.Config
	items map[string]*manifest.Supply

	mu     sync.Mutex
	states map[string]string
}

func newHarness(t *testing.T) *harness {
	cat, err := manifest.LoadDir(filepath.Join(apitest.RepoRoot(t), "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, items: map[string]*manifest.Supply{}, states: map[string]string{}}
	for i := range cat.Supplies {
		h.items[cat.Supplies[i].ID] = &cat.Supplies[i]
	}
	dir := t.TempDir()
	h.cfg = &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs")}
	h.s = New(Options{Config: h.cfg, Stores: h.stores})
	h.mux = http.NewServeMux()
	NewHandlers(h.s).Mount(h.mux, "/api/v1")
	return h
}

func (h *harness) stores(context.Context) ([]model.StoreEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []model.StoreEntry
	for id, st := range h.states {
		out = append(out, model.StoreEntry{ID: id, State: st})
	}
	return out, nil
}

func (h *harness) setState(id, st string) {
	h.mu.Lock()
	h.states[id] = st
	h.mu.Unlock()
}

func (h *harness) served(storeID, supplyID, variant string, params model.Params, dir string) core.Served {
	it := h.items[supplyID]
	if it == nil {
		h.t.Fatalf("no supply %s", supplyID)
	}
	v := "2026-11-18.0"
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	e := &model.StoreEntry{
		ID: storeID, SupplyID: supplyID, Title: it.Title, Variant: variant, Params: params, State: model.StoreReady,
		Version: &v, LastResuppliedAt: &at, AddedAt: at,
	}
	return core.Served{Entry: e, Item: it, Dir: dir}
}

func (h *harness) get(path, host string, hdr http.Header, status int) (*http.Response, []byte) {
	h.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	for k, v := range hdr {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	var body []byte
	switch {
	case resp.StatusCode == http.StatusNotModified:
		resp.Body.Close()
	case strings.HasPrefix(path, "/api/v1/maps/styles/"):
		// apitest only matches whole-segment templates, so /maps/styles/{style_id}.json is checked by schema.
		body = rec.Body.Bytes()
		schema, ct := "MapStyleDocument", "application/json"
		if resp.StatusCode != http.StatusOK {
			schema, ct = "Problem", "application/problem+json"
		}
		if got := resp.Header.Get("Content-Type"); got != ct {
			h.t.Errorf("%s: content type %q, want %q", path, got, ct)
		}
		if err := apitest.Portal(h.t).ValidateSchema(schema, body); err != nil {
			h.t.Error(err)
		}
	default:
		body = apitest.Portal(h.t).Check(h.t, "/api/v1", resp)
	}
	if resp.StatusCode != status {
		h.t.Fatalf("%s: status %d, want %d: %s", path, resp.StatusCode, status, body)
	}
	return resp, body
}

func (h *harness) info() Info {
	h.t.Helper()
	_, body := h.get("/api/v1/maps", "harbor.local", nil, http.StatusOK)
	var info Info
	if err := json.Unmarshal(body, &info); err != nil {
		h.t.Fatal(err)
	}
	return info
}

type styleDoc struct {
	Name    string                    `json:"name"`
	Glyphs  *string                   `json:"glyphs"`
	Sprite  *string                   `json:"sprite"`
	Sources map[string]map[string]any `json:"sources"`
	Layers  []map[string]any          `json:"layers"`
}

func (h *harness) style(id string) styleDoc {
	h.t.Helper()
	_, body := h.get("/api/v1/maps/styles/"+id+".json", "harbor.local:8080", nil, http.StatusOK)
	var st styleDoc
	if err := json.Unmarshal(body, &st); err != nil {
		h.t.Fatal(err)
	}
	return st
}

func (st styleDoc) layer(id string) map[string]any {
	for _, l := range st.Layers {
		if l["id"] == id {
			return l
		}
	}
	return nil
}

func (st styleDoc) ids() []string {
	var out []string
	for _, l := range st.Layers {
		out = append(out, l["id"].(string))
	}
	return out
}

func problemReason(t *testing.T, body []byte) string {
	var p struct {
		Type, Code, Reason string
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	return p.Reason
}

func TestServeMaps(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	root := t.TempDir()

	// Nothing stowed.
	if info := h.info(); info.Available || info.Reason == nil || *info.Reason != "not_stowed" || len(info.Styles) != 0 ||
		info.DefaultStyle != nil || info.Search.Available || *info.Search.Reason != "not_stowed" {
		t.Fatalf("empty info %+v", info)
	}
	_, body := h.get("/api/v1/maps/styles/light.json", "harbor.local", nil, http.StatusServiceUnavailable)
	if r := problemReason(t, body); r != "not_stowed" {
		t.Fatalf("reason %q", r)
	}

	ovDir := filepath.Join(root, "maps", stkOverview, "2026-11-18.0")
	for _, th := range []string{"base", "divisions", "places"} {
		writePMTiles(t, filepath.Join(ovDir, th+".pmtiles"), 0, 6, [4]float64{-180, -85, 180, 85})
	}
	rgDir := filepath.Join(root, "maps", stkRegion, "2026-11-18.0")
	for _, th := range []string{"base", "buildings", "transportation", "places", "divisions"} {
		writePMTiles(t, filepath.Join(rgDir, th+".pmtiles"), 0, 14, [4]float64{-73.6, 41.1, -69.8, 43})
	}
	writeFile(t, filepath.Join(rgDir, "notes.txt"), "not a theme")
	overview := h.served(stkOverview, "overture-overview", "z6", nil, ovDir)
	region := h.served(stkRegion, "overture-region", "standard", model.Params{
		"region": map[string]any{"id": "us-ma", "name": "Massachusetts", "bbox": []any{-73.5, 41.2, -69.9, 42.9}},
	}, rgDir)
	region.Entry.AddedAt = region.Entry.AddedAt.Add(time.Hour)
	for _, sv := range []core.Served{overview, region} {
		if err := h.s.Activate(ctx, sv); err != nil {
			t.Fatal(err)
		}
		if err := h.s.Health(ctx, sv); err != nil {
			t.Fatal(err)
		}
	}

	info := h.info()
	if !info.Available || info.Reason != nil || len(info.Styles) != 2 || *info.DefaultStyle != "light" ||
		info.Styles[0].URL != "/api/v1/maps/styles/light.json" || !info.Styles[0].Default || info.Styles[1].Default {
		t.Fatalf("info %+v", info)
	}
	if o := info.Overview; o == nil || o.Name != "World" || o.Kind != "overview" || o.MaxZoom != 6 || len(o.Files) != 3 ||
		o.Release != "2026-11-18.0" || o.State != "ready" {
		t.Fatalf("overview %+v", info.Overview)
	}
	if len(info.Regions) != 1 {
		t.Fatalf("regions %+v", info.Regions)
	}
	rg := info.Regions[0]
	if rg.Name != "Massachusetts" || rg.Kind != "region" || rg.BBox != [4]float64{-73.5, 41.2, -69.9, 42.9} || rg.MaxZoom != 14 ||
		!slices.Equal(rg.Themes, []string{"base", "buildings", "divisions", "places", "transportation"}) ||
		rg.Files[0].URL != "/maps/data/"+stkRegion+"/base.pmtiles" || rg.Files[0].Bytes != headerLen+64 {
		t.Fatalf("region %+v", rg)
	}
	if info.Bounds == nil || *info.Bounds != rg.BBox || math.Abs(info.View.Center.Lat-42.05) > 1e-9 || info.View.Zoom < 6 || info.View.Zoom > 9 {
		t.Fatalf("bounds %v view %+v", info.Bounds, info.View)
	}
	if info.Search.Available || *info.Search.Reason != "no_search_index" || len(info.Attribution) != 1 ||
		!strings.Contains(info.Attribution[0], "OpenStreetMap") {
		t.Fatalf("search %+v attribution %q", info.Search, info.Attribution)
	}

	st := h.style("light")
	if st.Name != "Snug Harbor light" || st.Glyphs != nil || st.Sprite != nil {
		t.Fatalf("style %s glyphs %v sprite %v", st.Name, st.Glyphs, st.Sprite)
	}
	if u := st.Sources["region-1-base"]["url"]; u != "pmtiles://http://harbor.local:8080/maps/data/"+stkRegion+"/base.pmtiles" {
		t.Fatalf("source url %v", u)
	}
	if len(st.Sources) != 8 {
		t.Fatalf("sources %v", st.Sources)
	}
	ids := st.ids()
	if ids[0] != "background" || ids[1] != "overview-0-base-land-cover" || ids[2] != "region-1-base-land-cover" ||
		ids[len(ids)-1] != "region-1-divisions-division-label" {
		t.Fatalf("layer order %v", ids)
	}
	idx := func(id string) int {
		i := slices.Index(ids, id)
		if i < 0 {
			t.Fatalf("no layer %s in %v", id, ids)
		}
		return i
	}
	if !(idx("region-1-buildings-building") < idx("region-1-transportation-minor-casing") &&
		idx("region-1-transportation-motorway") < idx("region-1-divisions-boundary-country") &&
		idx("region-1-transportation-road-label") < idx("overview-0-places-place-emergency")) {
		t.Fatalf("layer order %v", ids)
	}
	if slices.Contains(ids, "overview-0-transportation-rail") || slices.ContainsFunc(ids, func(s string) bool { return strings.Contains(s, "address") }) {
		t.Fatalf("layers for themes that aren't stowed: %v", ids)
	}
	em := st.layer("region-1-places-place-emergency")
	b, _ := json.Marshal(em)
	for _, want := range []string{`"harbor-"`, `"\"hospital\""`, `"Noto Sans Bold"`, `"#c62828"`, `"source-layer":"place"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("emergency layer has no %s: %s", want, b)
		}
	}
	if bg := st.Layers[0]["paint"].(map[string]any)["background-color"]; bg != lightPalette.Background {
		t.Fatalf("light background %v", bg)
	}
	if bg := h.style("dark").Layers[0]["paint"].(map[string]any)["background-color"]; bg != darkPalette.Background {
		t.Fatalf("dark background %v", bg)
	}

	// Conditional requests.
	resp, _ := h.get("/api/v1/maps/styles/light.json", "harbor.local:8080", nil, http.StatusOK)
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	h.get("/api/v1/maps/styles/light.json", "harbor.local:8080", http.Header{"If-None-Match": {etag}}, http.StatusNotModified)
	h.get("/api/v1/maps/styles/light.json", "10.0.0.5", http.Header{"If-None-Match": {etag}}, http.StatusOK)

	h.get("/api/v1/maps/styles/sepia.json", "harbor.local", nil, http.StatusNotFound)
	h.get("/api/v1/maps/styles/light.xml", "harbor.local", nil, http.StatusNotFound)

	// Gateway resolvers.
	if p, ok := h.s.MapFile(stkRegion, "buildings"); !ok || p != filepath.Join(rgDir, "buildings.pmtiles") {
		t.Fatalf("MapFile %q %v", p, ok)
	}
	if _, ok := h.s.MapFile(stkOverview, "buildings"); ok {
		t.Fatal("MapFile found a theme the overview doesn't have")
	}
	if d := h.s.AssetsDir(); d != "" {
		t.Fatalf("AssetsDir %q before assets are stowed", d)
	}

	// Styles on disk use root-relative URLs.
	disk, err := os.ReadFile(filepath.Join(h.cfg.MapStylesDir(), "light.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"pmtiles:///maps/data/`+stkRegion+`/base.pmtiles"`) {
		t.Fatalf("style on disk: %.300s", disk)
	}

	// The map assets add glyphs and a sprite.
	asDir := filepath.Join(root, "maps", stkAssets, "v1")
	inner := filepath.Join(asDir, "basemaps-assets-028c18f7")
	for _, f := range []string{"Noto Sans Regular", "Noto Sans Medium", "Noto Sans Italic"} {
		writeFile(t, filepath.Join(inner, "fonts", f, "0-255.pbf"), "pbf")
	}
	writeFile(t, filepath.Join(inner, "sprites", "v4", "light.json"), "{}")
	writeFile(t, filepath.Join(inner, "sprites", "v4", "dark.json"), "{}")
	writeFile(t, filepath.Join(inner, "README.md"), "assets")
	assets := h.served(stkAssets, "runtime-map-assets", "macos-arm64", nil, asDir)
	if err := h.s.Activate(ctx, assets); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Health(ctx, assets); err != nil {
		t.Fatal(err)
	}
	if d := h.s.AssetsDir(); d != inner {
		t.Fatalf("AssetsDir %q, want %q", d, inner)
	}
	st = h.style("dark")
	if st.Glyphs == nil || *st.Glyphs != "http://harbor.local:8080/maps/assets/fonts/{fontstack}/{range}.pbf" ||
		st.Sprite == nil || *st.Sprite != "http://harbor.local:8080/maps/assets/sprites/v4/dark" {
		t.Fatalf("glyphs %v sprite %v", st.Glyphs, st.Sprite)
	}
	b, _ = json.Marshal(st.layer("region-1-places-place-emergency"))
	if !strings.Contains(string(b), `"Noto Sans Medium"`) || strings.Contains(string(b), `"Noto Sans Bold"`) {
		t.Fatalf("bold text should use the Medium glyphs: %s", b)
	}
	h.setState(stkAssets, model.StoreOffline)
	if st := h.style("light"); st.Glyphs != nil || st.Sprite != nil {
		t.Fatal("glyphs from offline assets")
	}

	// An offline region drops out of the style; the overview keeps the section up.
	h.setState(stkRegion, model.StoreOffline)
	h.setState(stkOverview, model.StoreUpdating)
	info = h.info()
	if !info.Available || info.Regions[0].State != "offline" || info.Overview.State != "updating" {
		t.Fatalf("info %+v", info)
	}
	if st := h.style("light"); len(st.Sources) != 3 || st.layer("region-1-base-water") != nil || st.layer("overview-0-base-water") == nil {
		t.Fatalf("sources with an offline region: %v", st.Sources)
	}
	h.setState(stkOverview, model.StoreOffline)
	if info := h.info(); info.Available || *info.Reason != "dock_offline" || len(info.Styles) != 0 {
		t.Fatalf("info with every map offline %+v", info)
	}
	_, body = h.get("/api/v1/maps/styles/light.json", "harbor.local", nil, http.StatusServiceUnavailable)
	if r := problemReason(t, body); r != "dock_offline" {
		t.Fatalf("reason %q", r)
	}
	if ok, r := h.s.SectionState(ctx, nil); ok || r != "dock_offline" {
		t.Fatalf("SectionState %v %q", ok, r)
	}
	h.setState(stkOverview, model.StoreReady)
	h.setState(stkRegion, model.StoreReady)

	// A broken archive fails its health check.
	writeFile(t, filepath.Join(rgDir, "places.pmtiles"), "<html>not tiles</html>")
	if err := h.s.Health(ctx, region); !errors.Is(err, errNotPMTiles) {
		t.Fatalf("health of a broken archive: %v", err)
	}

	// Phase 2 map items are ignored.
	bm := h.served(stkBasemap, "protomaps-basemap", "full", nil, t.TempDir())
	if err := h.s.Activate(ctx, bm); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Health(ctx, bm); err != nil {
		t.Fatal(err)
	}

	// Without regions the map opens on the world.
	if err := h.s.Deactivate(ctx, region); err != nil {
		t.Fatal(err)
	}
	info = h.info()
	if !info.Available || len(info.Regions) != 0 || info.Bounds != nil || info.View.Zoom > 2 {
		t.Fatalf("overview-only info %+v", info)
	}
	if _, ok := h.s.MapFile(stkRegion, "base"); ok {
		t.Fatal("MapFile after deactivate")
	}
	if err := h.s.Deactivate(ctx, overview); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.MapStylesDir(), "light.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("style file left with nothing stowed: %v", err)
	}
}

func TestSearchHook(t *testing.T) {
	h := newHarness(t)
	rel := "2026-11-18.0"
	h.s.search = func(context.Context) SearchInfo {
		return SearchInfo{Available: true, Places: true, Divisions: true, Release: &rel}
	}
	dir := filepath.Join(t.TempDir(), "v")
	writePMTiles(t, filepath.Join(dir, "base.pmtiles"), 0, 14, [4]float64{-1, -1, 1, 1})
	if err := h.s.Activate(context.Background(), h.served(stkRegion, "overture-region", "essential", nil, dir)); err != nil {
		t.Fatal(err)
	}
	info := h.info()
	if !info.Search.Available || info.Search.Reason != nil || !info.Search.Places || info.Search.Addresses || *info.Search.Release != rel {
		t.Fatalf("search %+v", info.Search)
	}
	if info.Regions[0].Name != h.items["overture-region"].Title || info.Regions[0].BBox != [4]float64{-1, -1, 1, 1} {
		t.Fatalf("region without a region param %+v", info.Regions[0])
	}
}

func TestHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.pmtiles")
	writePMTiles(t, path, 2, 12, [4]float64{-73.5, 41.25, -69.9, 42.875})
	hd, err := readHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	if hd.MinZoom != 2 || hd.MaxZoom != 12 || hd.Bounds != [4]float64{-73.5, 41.25, -69.9, 42.875} {
		t.Fatalf("header %+v", hd)
	}
	b, _ := os.ReadFile(path)
	b[7] = 2
	if _, err := parseHeader(b, path); !errors.Is(err, errNotPMTiles) {
		t.Fatalf("v2 archive: %v", err)
	}
	if _, err := parseHeader(b[:50], path); !errors.Is(err, errNotPMTiles) {
		t.Fatalf("short header: %v", err)
	}
}

func TestGeometry(t *testing.T) {
	u := unionBBox([][4]float64{{-10, 0, 10, 5}, {170, -5, -170, 5}})
	if u != [4]float64{-180, -5, 180, 5} {
		t.Fatalf("union across the antimeridian %v", u)
	}
	if c := bboxCenter([4]float64{170, -10, -170, 10}); c.Lon != 180 && c.Lon != -180 {
		t.Fatalf("center across the antimeridian %+v", c)
	}
	if z := fitZoom([4]float64{-180, -85, 180, 85}); z > 1.5 {
		t.Fatalf("world zoom %v", z)
	}
}
