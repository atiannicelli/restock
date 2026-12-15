package maps

import (
	"fmt"
	"math"
	"slices"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// The style generator is a port of the portal's src/map/style.ts and src/map/groups.ts: the same layers, palettes
// and place group expression, so the daemon serves the style the portal is designed against.

// palette holds a style's colours.
type palette struct {
	Background, Water, WaterLine, WaterText                                        string
	Forest, Grass, Crop, Wetland, Barren, Snow, Urban                              string
	Park, Medical, Education, Cemetery, Industrial                                 string
	Building, BuildingLine                                                         string
	Motorway, MotorwayCasing, Trunk, Primary, Secondary, Minor, Casing, Path, Rail string
	BoundaryCountry, BoundaryRegion                                                string
	Text, TextMuted, Halo, Address, PlaceDot                                       string
}

var lightPalette = palette{
	Background: "#f3f0e8", Water: "#a9cde6", WaterLine: "#86b6d8", WaterText: "#2f5f84",
	Forest: "#cfe2c0", Grass: "#dde9cb", Crop: "#ece8d0", Wetland: "#d2e5dc", Barren: "#ebe5d8", Snow: "#f8fbfd", Urban: "#e9e5de",
	Park: "#cfe5bf", Medical: "#f5dcdc", Education: "#efe6cc", Cemetery: "#d8e3d2", Industrial: "#e6e1e8",
	Building: "#ddd5ca", BuildingLine: "#c9bfb2",
	Motorway: "#f0ad5e", MotorwayCasing: "#c9853a", Trunk: "#f5c582", Primary: "#fbe1a0", Secondary: "#fff2c4",
	Minor: "#ffffff", Casing: "#cbc3b6", Path: "#a99d89", Rail: "#9d968f",
	BoundaryCountry: "#7d6b98", BoundaryRegion: "#a796bd",
	Text: "#262626", TextMuted: "#5a5a5a", Halo: "#ffffff", Address: "#7a6f62", PlaceDot: "#7b6f8f",
}

var darkPalette = palette{
	Background: "#1b2026", Water: "#0f2b40", WaterLine: "#1d4361", WaterText: "#8bb7d8",
	Forest: "#1f3125", Grass: "#243326", Crop: "#2a2c22", Wetland: "#1f3130", Barren: "#2a2925", Snow: "#33393f", Urban: "#23272d",
	Park: "#1f3423", Medical: "#3a2427", Education: "#332f22", Cemetery: "#25302a", Industrial: "#2b2832",
	Building: "#2d333b", BuildingLine: "#3a424c",
	Motorway: "#a5743a", MotorwayCasing: "#6b4a24", Trunk: "#8c6a3d", Primary: "#6d5b3c", Secondary: "#55503f",
	Minor: "#3d454f", Casing: "#14181d", Path: "#7a7468", Rail: "#6d6a66",
	BoundaryCountry: "#a998c4", BoundaryRegion: "#6f6488",
	Text: "#ececec", TextMuted: "#b8b8b8", Halo: "#1b2026", Address: "#a59a8c", PlaceDot: "#a596bd",
}

// StyleIDs are the generated styles, the default first.
var StyleIDs = []string{"light", "dark"}

var styleTitles = map[string]string{"light": "Light", "dark": "Dark"}

func paletteFor(id string) (palette, bool) {
	switch id {
	case "light":
		return lightPalette, true
	case "dark":
		return darkPalette, true
	}
	return palette{}, false
}

// fonts are the text-font stacks of the style's three faces.
type fonts struct{ regular, bold, italic arr }

// look is what a layer template draws with.
type look struct {
	palette
	fonts
}

type (
	arr = []any
	obj = map[string]any
)

// portalFonts are the faces the portal bundles and renders with when a style has no glyphs.
var portalFonts = fonts{arr{"Noto Sans Regular"}, arr{"Noto Sans Bold"}, arr{"Noto Sans Italic"}}

var nameExpr = arr{"coalesce", arr{"get", "@name"}, arr{"get", "name"}, ""}

// group is an emergency group: its colour and the Overture categories drawn with its harbor-<group> icon.
type group struct {
	id, color  string
	categories []string
}

// groups are in GROUP_ORDER: most urgent first.
var groups = []group{
	{"hospital", "#c62828", []string{"hospital", "childrens_hospital", "general_hospital"}},
	{"urgent_care", "#d84315", []string{"urgent_care_clinic", "emergency_room", "urgent_care"}},
	{"pharmacy", "#2e7d32", []string{"pharmacy", "drugstore"}},
	{"shelter", "#6a1b9a", []string{"homeless_shelter", "emergency_shelter", "shelter"}},
	{"water", "#0277bd", []string{"drinking_water_dispenser", "drinking_water", "water_supplier"}},
	{"police", "#1565c0", []string{"police_department", "police_station"}},
	{"fire_station", "#e65100", []string{"fire_department", "fire_station"}},
	{"doctor", "#ad1457", []string{"doctor", "family_practice", "medical_center", "community_health_center", "walk_in_clinic"}},
	{"food", "#ef6c00", []string{"food_banks", "food_bank", "soup_kitchen", "community_kitchen"}},
	{"grocery", "#558b2f", []string{"grocery_store", "supermarket", "convenience_store"}},
	{"fuel", "#455a64", []string{"gas_station", "fuel_station"}},
	{"hardware", "#6d4c41", []string{"hardware_store", "home_improvement_store"}},
	{"lodging", "#4527a0", []string{"hotel", "motel", "hostel"}},
	{"community_centre", "#00838f", []string{"community_center", "community_centre", "town_hall", "civic_center"}},
}

// placeGroupExpr is the emergency group of a place feature, or "other". Tiles carry categories as a JSON string (and
// newer releases a basic_category), so whole quoted category names are matched inside them.
func placeGroupExpr() arr {
	haystack := arr{"concat", `"`, arr{"to-string", arr{"coalesce", arr{"get", "basic_category"}, ""}}, `"`,
		arr{"to-string", arr{"coalesce", arr{"get", "categories"}, ""}}}
	out := arr{"case"}
	for _, g := range groups {
		anyOf := arr{"any"}
		for _, c := range g.categories {
			anyOf = append(anyOf, arr{"in", `"` + c + `"`, haystack})
		}
		out = append(out, anyOf, g.id)
	}
	return append(out, "other")
}

func lerp(stops ...[2]float64) arr {
	out := arr{"interpolate", arr{"exponential", 1.6}, arr{"zoom"}}
	for _, s := range stops {
		out = append(out, s[0], s[1])
	}
	return out
}

var roadClasses = map[string][]string{
	"motorway":  {"motorway"},
	"trunk":     {"trunk"},
	"primary":   {"primary"},
	"secondary": {"secondary"},
	"tertiary":  {"tertiary"},
	"minor":     {"residential", "living_street", "unclassified", "service", "unknown"},
	"path":      {"pedestrian", "footway", "steps", "path", "track", "cycleway", "bridleway", "sidewalk", "crosswalk"},
}

func classIn(classes []string) arr {
	l := make(arr, len(classes))
	for i, c := range classes {
		l[i] = c
	}
	return arr{"in", arr{"get", "class"}, arr{"literal", l}}
}

func strs(s ...string) arr {
	out := make(arr, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// styleSource is one theme file of one stocked map.
type styleSource struct{ id, theme string }

type layerTemplate func(s styleSource, p look) []obj

type themeLayers struct {
	theme  string
	layers []layerTemplate
}

func one(fn func(s styleSource, p look) obj) layerTemplate {
	return func(s styleSource, p look) []obj { return []obj{fn(s, p)} }
}

func roadLayers(id string, classes []string, minzoom int, widths [][2]float64, color, casing func(look) string) layerTemplate {
	return func(s styleSource, p look) []obj {
		filter := arr{"all", arr{"==", arr{"get", "subtype"}, "road"}, classIn(classes)}
		var out []obj
		if casing != nil {
			wider := make([][2]float64, len(widths))
			for i, w := range widths {
				wider[i] = [2]float64{w[0], w[1] + 2}
			}
			out = append(out, obj{
				"id": s.id + "-" + id + "-casing", "type": "line", "source": s.id, "source-layer": "segment",
				"minzoom": max(minzoom, 10), "filter": filter,
				"layout": obj{"line-cap": "round", "line-join": "round"},
				"paint":  obj{"line-color": casing(p), "line-width": lerp(wider...)},
			})
		}
		return append(out, obj{
			"id": s.id + "-" + id, "type": "line", "source": s.id, "source-layer": "segment",
			"minzoom": minzoom, "filter": filter,
			"layout": obj{"line-cap": "round", "line-join": "round"},
			"paint":  obj{"line-color": color(p), "line-width": lerp(widths...)},
		})
	}
}

var baseLayers = themeLayers{"base", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-land-cover", "type": "fill", "source": s.id, "source-layer": "land_cover",
			"paint": obj{
				"fill-color": arr{"match", arr{"get", "subtype"},
					"forest", p.Forest,
					strs("grass", "shrub"), p.Grass,
					"crop", p.Crop,
					strs("wetland", "mangrove", "moss"), p.Wetland,
					"barren", p.Barren,
					"snow", p.Snow,
					"urban", p.Urban,
					p.Background,
				},
				"fill-opacity": arr{"interpolate", arr{"linear"}, arr{"zoom"}, 0, 0.9, 12, 0.6},
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-land", "type": "fill", "source": s.id, "source-layer": "land",
			"filter": arr{"match", arr{"get", "subtype"}, strs("forest", "grass", "shrub", "wetland", "sand", "rock", "glacier"), true, false},
			"paint": obj{
				"fill-color": arr{"match", arr{"get", "subtype"},
					"forest", p.Forest,
					strs("grass", "shrub"), p.Grass,
					"wetland", p.Wetland,
					"glacier", p.Snow,
					p.Barren,
				},
				"fill-opacity": 0.7,
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-land-use", "type": "fill", "source": s.id, "source-layer": "land_use", "minzoom": 9,
			"filter": arr{"match", arr{"get", "subtype"},
				strs("park", "recreation", "protected", "medical", "education", "cemetery", "industrial", "golf", "campground"), true, false},
			"paint": obj{
				"fill-color": arr{"match", arr{"get", "subtype"},
					strs("park", "recreation", "protected", "golf", "campground"), p.Park,
					"medical", p.Medical,
					"education", p.Education,
					"cemetery", p.Cemetery,
					"industrial", p.Industrial,
					p.Urban,
				},
				"fill-opacity": 0.8,
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-water", "type": "fill", "source": s.id, "source-layer": "water",
			"filter": arr{"==", arr{"geometry-type"}, "Polygon"},
			"paint":  obj{"fill-color": p.Water},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-waterway", "type": "line", "source": s.id, "source-layer": "water", "minzoom": 8,
			"filter": arr{"==", arr{"geometry-type"}, "LineString"},
			"layout": obj{"line-cap": "round", "line-join": "round"},
			"paint": obj{
				"line-color": p.WaterLine,
				"line-width": lerp([2]float64{8, 0.5}, [2]float64{14, 2}, [2]float64{18, 6}),
				"line-dasharray": arr{"case", arr{"==", arr{"get", "is_intermittent"}, true},
					arr{"literal", arr{2, 2}}, arr{"literal", arr{1, 0}}},
			},
		}
	}),
}}

var buildingLayers = themeLayers{"buildings", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-building", "type": "fill", "source": s.id, "source-layer": "building", "minzoom": 14,
			"paint": obj{
				"fill-color":         p.Building,
				"fill-outline-color": p.BuildingLine,
				"fill-opacity":       arr{"interpolate", arr{"linear"}, arr{"zoom"}, 14, 0.4, 16, 1},
			},
		}
	}),
}}

var transportationLayers = themeLayers{"transportation", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-path", "type": "line", "source": s.id, "source-layer": "segment", "minzoom": 14,
			"filter": arr{"all", arr{"==", arr{"get", "subtype"}, "road"}, classIn(roadClasses["path"])},
			"layout": obj{"line-join": "round"},
			"paint": obj{
				"line-color":     p.Path,
				"line-width":     lerp([2]float64{14, 0.6}, [2]float64{18, 2}),
				"line-dasharray": arr{"literal", arr{2, 1.5}},
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-rail", "type": "line", "source": s.id, "source-layer": "segment", "minzoom": 8,
			"filter": arr{"==", arr{"get", "subtype"}, "rail"},
			"paint":  obj{"line-color": p.Rail, "line-width": lerp([2]float64{8, 0.5}, [2]float64{16, 2})},
		}
	}),
	roadLayers("minor", roadClasses["minor"], 12, [][2]float64{{12, 0.5}, {14, 2}, {18, 14}},
		func(p look) string { return p.Minor }, func(p look) string { return p.Casing }),
	roadLayers("tertiary", roadClasses["tertiary"], 9, [][2]float64{{9, 0.5}, {13, 2}, {18, 18}},
		func(p look) string { return p.Minor }, func(p look) string { return p.Casing }),
	roadLayers("secondary", roadClasses["secondary"], 8, [][2]float64{{8, 0.5}, {13, 2.5}, {18, 20}},
		func(p look) string { return p.Secondary }, func(p look) string { return p.Casing }),
	roadLayers("primary", roadClasses["primary"], 6, [][2]float64{{6, 0.5}, {12, 3}, {18, 22}},
		func(p look) string { return p.Primary }, func(p look) string { return p.Casing }),
	roadLayers("trunk", roadClasses["trunk"], 5, [][2]float64{{5, 0.6}, {12, 3.5}, {18, 24}},
		func(p look) string { return p.Trunk }, func(p look) string { return p.MotorwayCasing }),
	roadLayers("motorway", roadClasses["motorway"], 4, [][2]float64{{4, 0.6}, {12, 4}, {18, 26}},
		func(p look) string { return p.Motorway }, func(p look) string { return p.MotorwayCasing }),
}}

var divisionLayers = themeLayers{"divisions", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-boundary-region", "type": "line", "source": s.id, "source-layer": "division_boundary", "minzoom": 3,
			"filter": arr{"all", arr{"==", arr{"get", "subtype"}, "region"}, arr{"!=", arr{"get", "class"}, "maritime"}},
			"paint": obj{
				"line-color":     p.BoundaryRegion,
				"line-width":     lerp([2]float64{3, 0.5}, [2]float64{10, 1.5}),
				"line-dasharray": arr{"literal", arr{3, 2}},
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-boundary-country", "type": "line", "source": s.id, "source-layer": "division_boundary",
			"filter": arr{"all", arr{"==", arr{"get", "subtype"}, "country"}, arr{"!=", arr{"get", "class"}, "maritime"}},
			"paint":  obj{"line-color": p.BoundaryCountry, "line-width": lerp([2]float64{0, 0.6}, [2]float64{10, 2.5})},
		}
	}),
}}

var addressLayers = themeLayers{"addresses", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-address", "type": "symbol", "source": s.id, "source-layer": "address", "minzoom": 17,
			"layout": obj{
				"text-field": arr{"to-string", arr{"coalesce", arr{"get", "number"}, ""}},
				"text-font":  p.regular,
				"text-size":  10,
			},
			"paint": obj{"text-color": p.Address, "text-halo-color": p.Halo, "text-halo-width": 1},
		}
	}),
}}

var roadLabelLayers = themeLayers{"transportation", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-road-label", "type": "symbol", "source": s.id, "source-layer": "segment", "minzoom": 13,
			"filter": arr{"all", arr{"==", arr{"get", "subtype"}, "road"}, arr{"!", classIn(roadClasses["path"])}},
			"layout": obj{
				"symbol-placement": "line",
				"text-field":       nameExpr,
				"text-font":        p.regular,
				"text-size":        lerp([2]float64{13, 10}, [2]float64{18, 14}),
				"text-max-angle":   30,
			},
			"paint": obj{"text-color": p.TextMuted, "text-halo-color": p.Halo, "text-halo-width": 1.5},
		}
	}),
}}

var waterLabelLayers = themeLayers{"base", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-water-label", "type": "symbol", "source": s.id, "source-layer": "water",
			"filter": arr{"all", arr{"==", arr{"geometry-type"}, "Point"}, arr{"has", "@name"}},
			"layout": obj{"text-field": nameExpr, "text-font": p.italic, "text-size": 12, "text-max-width": 8},
			"paint":  obj{"text-color": p.WaterText, "text-halo-color": p.Halo, "text-halo-width": 1},
		}
	}),
}}

func confident() arr { return arr{">=", arr{"coalesce", arr{"get", "confidence"}, 1}, 0.5} }

var placeLayers = themeLayers{"places", []layerTemplate{
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-place-dot", "type": "circle", "source": s.id, "source-layer": "place", "minzoom": 16,
			"filter": arr{"all", confident(), arr{"==", placeGroupExpr(), "other"}},
			"paint": obj{
				"circle-radius":       3,
				"circle-color":        p.PlaceDot,
				"circle-stroke-color": p.Halo,
				"circle-stroke-width": 1,
			},
		}
	}),
	one(func(s styleSource, p look) obj {
		return obj{
			"id": s.id + "-place-label", "type": "symbol", "source": s.id, "source-layer": "place", "minzoom": 17,
			"filter": arr{"all", confident(), arr{"==", placeGroupExpr(), "other"}},
			"layout": obj{
				"text-field":     nameExpr,
				"text-font":      p.regular,
				"text-size":      11,
				"text-anchor":    "top",
				"text-offset":    arr{0, 0.6},
				"text-max-width": 8,
				"text-optional":  true,
			},
			"paint": obj{"text-color": p.TextMuted, "text-halo-color": p.Halo, "text-halo-width": 1.2},
		}
	}),
	one(func(s styleSource, p look) obj {
		order := arr{"match", placeGroupExpr()}
		colors := arr{"match", placeGroupExpr()}
		for i, g := range groups {
			order = append(order, g.id, i)
			colors = append(colors, g.id, g.color)
		}
		return obj{
			"id": s.id + "-place-emergency", "type": "symbol", "source": s.id, "source-layer": "place", "minzoom": 12,
			"filter": arr{"all", confident(), arr{"!=", placeGroupExpr(), "other"}},
			"layout": obj{
				"icon-image":         arr{"concat", "harbor-", placeGroupExpr()},
				"icon-size":          arr{"interpolate", arr{"linear"}, arr{"zoom"}, 12, 0.7, 16, 1},
				"icon-allow-overlap": false,
				"symbol-sort-key":    append(order, 99),
				"text-field":         arr{"step", arr{"zoom"}, "", 14, nameExpr},
				"text-font":          p.bold,
				"text-size":          11,
				"text-anchor":        "top",
				"text-offset":        arr{0, 1.1},
				"text-max-width":     9,
				"text-optional":      true,
			},
			"paint": obj{
				"text-color":      append(colors, p.Text),
				"text-halo-color": p.Halo,
				"text-halo-width": 1.4,
			},
		}
	}),
}}

var divisionLabelLayers = themeLayers{"divisions", []layerTemplate{
	one(func(s styleSource, p look) obj {
		// Zoom has to be the outer expression, so each stop picks a size by subtype.
		size := arr{"interpolate", arr{"linear"}, arr{"zoom"}}
		for _, st := range [][4]float64{{2, 11, 10, 11}, {6, 16, 12, 11}, {8, 16, 14, 11}, {14, 16, 14, 16}} {
			size = append(size, st[0], arr{"match", arr{"get", "subtype"}, "country", st[1], "region", st[2], "locality", st[3], 11})
		}
		return obj{
			"id": s.id + "-division-label", "type": "symbol", "source": s.id, "source-layer": "division",
			"filter": arr{"match", arr{"get", "subtype"}, strs("country", "region", "county", "locality", "neighborhood"), true, false},
			"layout": obj{
				"text-field":          nameExpr,
				"text-font":           arr{"match", arr{"get", "subtype"}, strs("country", "region"), arr{"literal", p.bold}, arr{"literal", p.regular}},
				"text-size":           size,
				"text-transform":      arr{"match", arr{"get", "subtype"}, strs("country", "region"), "uppercase", "none"},
				"text-letter-spacing": arr{"match", arr{"get", "subtype"}, strs("country", "region"), 0.08, 0},
				"text-max-width":      8,
				"symbol-sort-key":     arr{"-", 0, arr{"coalesce", arr{"get", "population"}, 0}},
				"visibility":          "visible",
			},
			"minzoom": 2,
			"paint": obj{
				"text-color":      arr{"match", arr{"get", "subtype"}, strs("county", "neighborhood"), p.TextMuted, p.Text},
				"text-halo-color": p.Halo,
				"text-halo-width": 1.5,
			},
		}
	}),
}}

// layerOrder is back to front. Labels come last so they draw over every source.
var layerOrder = []themeLayers{
	baseLayers, buildingLayers, transportationLayers, divisionLayers, addressLayers,
	roadLabelLayers, waterLabelLayers, placeLayers, divisionLabelLayers,
}

// styleInput is what a style is built from.
type styleInput struct {
	overview *MapSource
	regions  []MapSource
	// origin is put before every /maps/ URL; "" leaves them root-relative.
	origin string
	// glyphs are the font stacks runtime-map-assets has, when it is ready. Without them the style has no glyphs or
	// sprite and the portal draws text with its bundled Noto Sans.
	glyphs *fonts
}

// buildStyle builds a MapLibre style from the stocked maps: the world overview underneath, then each region, with
// the same layers for every source so regions blend into the overview.
func buildStyle(id string, in styleInput) (obj, error) {
	pal, ok := paletteFor(id)
	if !ok {
		return nil, fmt.Errorf("maps: no style %q", id)
	}
	p := look{pal, portalFonts}
	if in.glyphs != nil {
		p.fonts = *in.glyphs
	}
	var all []MapSource
	if in.overview != nil {
		all = append(all, *in.overview)
	}
	all = append(all, in.regions...)
	var sources []styleSource
	specs := obj{}
	for i, m := range all {
		if m.State == model.StockOffline {
			continue
		}
		for _, f := range m.Files {
			sid := fmt.Sprintf("%s-%d-%s", m.Kind, i, f.Theme)
			sources = append(sources, styleSource{id: sid, theme: f.Theme})
			specs[sid] = obj{"type": "vector", "url": "pmtiles://" + in.origin + f.URL}
		}
	}
	layers := []obj{{"id": "background", "type": "background", "paint": obj{"background-color": p.Background}}}
	for _, g := range layerOrder {
		for _, tmpl := range g.layers {
			for _, s := range sources {
				if s.theme == g.theme {
					layers = append(layers, tmpl(s, p)...)
				}
			}
		}
	}
	style := obj{
		"version":  8,
		"name":     "Snug Harbor " + id,
		"metadata": obj{"restock:theme": id},
		"sources":  specs,
		"layers":   layers,
	}
	if in.glyphs != nil {
		style["glyphs"] = in.origin + AssetsPath + "fonts/{fontstack}/{range}.pbf"
		style["sprite"] = in.origin + AssetsPath + "sprites/v4/" + id
	}
	return style, nil
}

// fitZoom is the zoom at which a bbox roughly fills a laptop-sized map.
func fitZoom(b [4]float64) float64 {
	lon := b[2] - b[0]
	if lon <= 0 {
		lon += 360
	}
	lat := math.Abs(b[3] - b[1])
	z := math.Min(math.Log2(700/math.Max(lon, 1e-6)), math.Log2(400/math.Max(lat, 1e-6)))
	return math.Round(math.Max(0, math.Min(16, z))*10) / 10
}

func bboxCenter(b [4]float64) Location {
	lon := (b[0] + b[2]) / 2
	if b[0] > b[2] {
		lon += 180
		if lon > 180 {
			lon -= 360
		}
	}
	return Location{Lat: (b[1] + b[3]) / 2, Lon: lon}
}

// unionBBox covers every box. A box across the antimeridian widens the result to every longitude.
func unionBBox(boxes [][4]float64) [4]float64 {
	u := boxes[0]
	cross := false
	for _, b := range boxes {
		cross = cross || b[0] > b[2]
		u = [4]float64{math.Min(u[0], b[0]), math.Min(u[1], b[1]), math.Max(u[2], b[2]), math.Max(u[3], b[3])}
	}
	if cross {
		u[0], u[2] = -180, 180
	}
	return u
}

var themeEnum = []string{"addresses", "base", "buildings", "divisions", "places", "transportation"}

func isTheme(t string) bool { return slices.Contains(themeEnum, t) }
