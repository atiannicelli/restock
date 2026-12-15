package builder

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/encoding/wkb"
	"github.com/paulmach/orb/planar"
	"github.com/paulmach/orb/simplify"

	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

var divisionFields = []field{
	plain("id"), namesField("names"), plain("subtype"), plain("country"), plain("region"), plain("population"),
	plain("hierarchies"), plain("class"),
}

var areaFields = []field{
	plain("id"), plain("division_id"), namesField("names"), plain("subtype"), plain("country"), plain("region"),
	plain("class"), plain("is_land"),
}

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

type hierEl struct {
	DivisionID string `json:"division_id"`
	Subtype    string `json:"subtype"`
	Name       string `json:"name"`
}

type divisionRec struct {
	ID          string     `json:"id"`
	Names       *names     `json:"names"`
	Subtype     string     `json:"subtype"`
	Country     string     `json:"country"`
	Region      string     `json:"region"`
	Population  *int64     `json:"population"`
	Hierarchies [][]hierEl `json:"hierarchies"`
}

type areaRec struct {
	ID         string `json:"id"`
	DivisionID string `json:"division_id"`
	Names      *names `json:"names"`
	Subtype    string `json:"subtype"`
	Country    string `json:"country"`
	Region     string `json:"region"`
	Class      string `json:"class"`
	IsLand     *bool  `json:"is_land"`
}

// area is a division's boundary, clipped to the region and simplified.
type area struct {
	rec   areaRec
	land  bool
	geom  orb.MultiPolygon
	bbox  [4]float64
	label orb.Point
}

type division struct {
	id, name, namesJSON, subtype, country, region string
	population                                    *int64
	lon, lat                                      float64
	bbox                                          [4]float64
	parents                                       []search.DivisionRef
	area                                          []byte
	bound                                         orb.Bound
	ftsName, ftsNames                             string
}

// divisionSet joins division rows with their areas.
type divisionSet struct {
	cov       *search.Coverage
	clipTo    *orb.Bound
	areas     map[string]*area
	rows      map[string]*divisionRec
	labels    map[string]orb.Point
	parentsOf map[string][]search.DivisionRef
	order     []string
}

func newDivisionSet(cov *search.Coverage) *divisionSet {
	s := &divisionSet{cov: cov, areas: map[string]*area{}, rows: map[string]*divisionRec{},
		labels: map[string]orb.Point{}, parentsOf: map[string][]search.DivisionRef{}}
	b := cov.BBox
	if b[0] <= b[2] {
		mx := math.Max(0.01, 0.02*(b[2]-b[0]))
		my := math.Max(0.01, 0.02*(b[3]-b[1]))
		s.clipTo = &orb.Bound{Min: orb.Point{math.Max(-180, b[0]-mx), math.Max(-90, b[1]-my)},
			Max: orb.Point{math.Min(180, b[2]+mx), math.Min(90, b[3]+my)}}
	}
	return s
}

// tolerance is the simplification tolerance in degrees for a subtype's boundary.
func tolerance(subtype string) float64 {
	switch subtype {
	case "country", "dependency", "macroregion":
		return 0.0005
	case "region", "macrocounty", "county":
		return 0.0002
	}
	return 0.00005
}

func (s *divisionSet) addArea(j string, g []byte, box [4]float64) {
	var r areaRec
	if json.Unmarshal([]byte(j), &r) != nil || r.DivisionID == "" || len(g) == 0 {
		return
	}
	geom, err := wkb.Unmarshal(g)
	if err != nil {
		return
	}
	mp := multiPolygon(geom)
	if len(mp) == 0 {
		return
	}
	a := &area{rec: r, land: (r.IsLand != nil && *r.IsLand) || r.Class == "land", bbox: box, label: labelPoint(mp, box)}
	if s.clipTo != nil {
		mp = multiPolygon(clip.Geometry(*s.clipTo, mp))
	}
	mp = cleanPolygons(multiPolygon(simplify.DouglasPeucker(tolerance(r.Subtype)).Simplify(mp)))
	if len(mp) == 0 {
		return
	}
	a.geom = mp
	old := s.areas[r.DivisionID]
	switch {
	case old == nil || (a.land && !old.land):
		s.areas[r.DivisionID] = a
	case old.land == a.land:
		old.geom = append(old.geom, a.geom...)
		old.bbox = union(old.bbox, a.bbox)
	}
}

func (s *divisionSet) addRow(j string, g []byte, box [4]float64) {
	var r divisionRec
	if json.Unmarshal([]byte(j), &r) != nil || r.ID == "" {
		return
	}
	for _, h := range r.Hierarchies {
		for i, el := range h {
			if _, ok := s.parentsOf[el.DivisionID]; ok || el.DivisionID == "" {
				continue
			}
			s.parentsOf[el.DivisionID] = refs(h[:i], "")
		}
	}
	if _, ok := s.rows[r.ID]; ok {
		return
	}
	s.rows[r.ID] = &r
	s.labels[r.ID] = pointOf(g, box)
	s.order = append(s.order, r.ID)
}

// divisions returns the divisions to index: rows whose label point is in the region or that have an area there,
// then the areas whose division row lies outside the region (larger parents such as the state or country).
func (s *divisionSet) divisions() []*division {
	var out []*division
	for _, id := range s.order {
		r := s.rows[id]
		pt := s.labels[id]
		a := s.areas[id]
		if a == nil && !s.cov.Contains(pt[0], pt[1]) {
			continue
		}
		d := newDivision(id, r.Names, r.Subtype, r.Country, r.Region, pt, a)
		if d == nil {
			continue
		}
		d.population = r.Population
		if len(r.Hierarchies) > 0 {
			d.parents = refs(r.Hierarchies[0], id)
		}
		out = append(out, d)
	}
	ids := make([]string, 0, len(s.areas))
	for id := range s.areas {
		if _, ok := s.rows[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		a := s.areas[id]
		d := newDivision(id, a.rec.Names, a.rec.Subtype, a.rec.Country, a.rec.Region, a.label, a)
		if d == nil {
			continue
		}
		d.parents = s.parentsOf[id]
		out = append(out, d)
	}
	for _, d := range out {
		if d.parents == nil {
			d.parents = []search.DivisionRef{}
		}
	}
	return out
}

func newDivision(id string, nm *names, subtype, country, region string, pt orb.Point, a *area) *division {
	country = strings.ToUpper(strings.TrimSpace(country))
	if nm == nil || strings.TrimSpace(nm.Primary) == "" || !search.ValidSubtype(subtype) || !countryCode.MatchString(country) {
		return nil
	}
	name := strings.TrimSpace(nm.Primary)
	d := &division{id: id, name: name, namesJSON: mustJSON(names{Primary: name, Common: nm.Common}), subtype: subtype,
		country: country, region: strings.TrimSpace(region), lon: pt[0], lat: pt[1],
		bbox: [4]float64{pt[0], pt[1], pt[0], pt[1]}}
	if a != nil {
		d.bbox = a.bbox
		var g orb.Geometry = a.geom
		if len(a.geom) == 1 {
			g = a.geom[0]
		}
		if b, err := wkb.Marshal(g); err == nil {
			d.area = b
			d.bound = a.geom.Bound()
		}
	}
	nameWords := []string{name}
	if v := deApostrophe(name); v != name {
		nameWords = append(nameWords, v)
	}
	d.ftsName = strings.Join(nameWords, " ")
	var common []string
	for _, v := range nm.Common {
		common = append(common, v)
	}
	slices.Sort(common)
	d.ftsNames = strings.Join(dedupe(common), " ")
	return d
}

// refs turns a top-down hierarchy into parent references, nearest first, without self.
func refs(h []hierEl, self string) []search.DivisionRef {
	out := []search.DivisionRef{}
	for i := len(h) - 1; i >= 0; i-- {
		el := h[i]
		if el.DivisionID == self || el.DivisionID == "" || el.Name == "" || !search.ValidSubtype(el.Subtype) {
			continue
		}
		out = append(out, search.DivisionRef{ID: el.DivisionID, Name: el.Name, Subtype: el.Subtype})
	}
	return out
}

func multiPolygon(g orb.Geometry) orb.MultiPolygon {
	switch v := g.(type) {
	case orb.Polygon:
		if len(v) == 0 {
			return nil
		}
		return orb.MultiPolygon{v}
	case orb.MultiPolygon:
		return v
	case orb.Collection:
		var out orb.MultiPolygon
		for _, c := range v {
			out = append(out, multiPolygon(c)...)
		}
		return out
	}
	return nil
}

// cleanPolygons drops rings that simplification or clipping collapsed, and polygons that lost their outer ring.
func cleanPolygons(mp orb.MultiPolygon) orb.MultiPolygon {
	out := mp[:0]
	for _, p := range mp {
		if len(p) == 0 || len(p[0]) < 4 || planar.Area(p[0]) == 0 {
			continue
		}
		q := orb.Polygon{p[0]}
		for _, r := range p[1:] {
			if len(r) >= 4 {
				q = append(q, r)
			}
		}
		out = append(out, q)
	}
	return out
}

// labelPoint is the centroid of the largest polygon when it lies inside it, else the bbox centre.
func labelPoint(mp orb.MultiPolygon, box [4]float64) orb.Point {
	var best orb.Polygon
	var bestArea float64
	for _, p := range mp {
		if len(p) == 0 {
			continue
		}
		if a := math.Abs(planar.Area(p[0])); best == nil || a > bestArea {
			best, bestArea = p, a
		}
	}
	if best != nil {
		if c, _ := planar.CentroidArea(best); planar.PolygonContains(best, c) {
			return c
		}
	}
	return orb.Point{(box[0] + box[2]) / 2, (box[1] + box[3]) / 2}
}

func pointOf(g []byte, box [4]float64) orb.Point {
	if len(g) > 0 {
		if p, err := wkb.Unmarshal(g); err == nil {
			if pt, ok := p.(orb.Point); ok {
				return pt
			}
		}
	}
	return orb.Point{(box[0] + box[2]) / 2, (box[1] + box[3]) / 2}
}

func union(a, b [4]float64) [4]float64 {
	return [4]float64{math.Min(a[0], b[0]), math.Min(a[1], b[1]), math.Max(a[2], b[2]), math.Max(a[3], b[3])}
}
