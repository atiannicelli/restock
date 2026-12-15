package search

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"
	"github.com/paulmach/orb/planar"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const (
	defaultLimit   = 20
	maxLimit       = 100
	maxOffset      = 10000
	maxCandidates  = 2500
	nearDecayKm    = 5.0
	divisionDecay  = 50.0
	defaultRadiusM = 25000
)

func invalid(param, msg string) error {
	return problem.InvalidParams(param+" "+msg, problem.FieldError{Pointer: param, Message: msg})
}

func normPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = defaultLimit
	}
	return min(limit, maxLimit), max(0, min(offset, maxOffset))
}

// ranked is a query candidate. Lower keys sort first; ties break on tie, then id.
type ranked[T any] struct {
	id  string
	key float64
	tie string
	v   T
}

func sortRanked[T any](c []ranked[T]) {
	slices.SortStableFunc(c, func(a, b ranked[T]) int {
		if x := cmp.Compare(a.key, b.key); x != 0 {
			return x
		}
		if x := cmp.Compare(a.tie, b.tie); x != 0 {
			return x
		}
		return cmp.Compare(a.id, b.id)
	})
}

// mergePage dedupes candidates from several shards by id, sorts them and cuts the page.
func mergePage[T any](c []ranked[T], offset, limit int) ([]T, int) {
	sortRanked(c)
	seen := make(map[string]bool, len(c))
	out := make([]T, 0, limit)
	dupes, i := 0, 0
	for _, r := range c {
		if seen[r.id] {
			dupes++
			continue
		}
		seen[r.id] = true
		if i >= offset && len(out) < limit {
			out = append(out, r.v)
		}
		i++
	}
	return out, dupes
}

func paging(total, offset, limit, n int) (int, *int) {
	total = max(total, offset+n)
	if n == limit && offset+limit < total {
		next := offset + limit
		return total, &next
	}
	return total, nil
}

func strPtr(ns sql.NullString) *string {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	s := ns.String
	return &s
}

func ptr[T any](v T) *T { return &v }

func loc(lat, lon float64) Location { return Location{Lat: round(lat, 7), Lon: round(lon, 7)} }

func bboxSQL(b *[4]float64, lon, lat string) (string, []any) {
	if b[0] <= b[2] {
		return fmt.Sprintf("%s BETWEEN ? AND ? AND %s BETWEEN ? AND ?", lon, lat), []any{b[0], b[2], b[1], b[3]}
	}
	return fmt.Sprintf("(%s >= ? OR %s <= ?) AND %s BETWEEN ? AND ?", lon, lon, lat), []any{b[0], b[2], b[1], b[3]}
}

// ---------- places ----------

const placeCols = `p.id, p.name, p.category, p.grp, p.address_line, p.confidence, p.lon, p.lat`

type placeRow struct {
	id, name                   string
	category, grp, addressLine sql.NullString
	confidence, lon, lat       float64
}

func (r *placeRow) dest() []any {
	return []any{&r.id, &r.name, &r.category, &r.grp, &r.addressLine, &r.confidence, &r.lon, &r.lat}
}

func (r *placeRow) summary(near *Point) PlaceSummary {
	s := PlaceSummary{
		ID:          r.id,
		Name:        r.name,
		Category:    strPtr(r.category),
		Group:       strPtr(r.grp),
		Location:    loc(r.lat, r.lon),
		AddressLine: strPtr(r.addressLine),
		Confidence:  round(math.Max(0, math.Min(1, r.confidence)), 4),
	}
	if s.Category != nil {
		s.CategoryTitle = ptr(CategoryTitle(*s.Category))
	}
	if near != nil {
		s.DistanceM = ptr(round(Haversine(near.Lat, near.Lon, r.lat, r.lon), 1))
		s.BearingDeg = ptr(round(Bearing(near.Lat, near.Lon, r.lat, r.lon), 1))
	}
	return s
}

// SearchPlaces finds places by name, category or emergency group.
func (ix *Index) SearchPlaces(ctx context.Context, q PlaceQuery) (*PlaceResults, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Q == "" && q.Category == "" && q.Group == "" {
		return nil, invalid("q", "q, category or group is required")
	}
	if q.Group != "" && !ValidGroup(q.Group) {
		return nil, invalid("group", "unknown emergency group")
	}
	q.Limit, q.Offset = normPage(q.Limit, q.Offset)
	var res *PlaceResults
	err := ix.read(func(list []*shard) error {
		var err error
		res, err = searchPlaces(ctx, list, q, "AND")
		if err == nil && res.Total == 0 && len(Tokens(q.Q)) > 1 {
			res, err = searchPlaces(ctx, list, q, "OR")
		}
		return err
	})
	return res, err
}

func searchPlaces(ctx context.Context, list []*shard, q PlaceQuery, op string) (*PlaceResults, error) {
	want := q.Offset + q.Limit
	var all []ranked[PlaceSummary]
	total := 0
	for _, s := range list {
		c, n, err := s.searchPlaces(ctx, q, op, want)
		if err != nil {
			return nil, err
		}
		all = append(all, c...)
		total += n
	}
	page, dupes := mergePage(all, q.Offset, q.Limit)
	res := &PlaceResults{Results: page, Offset: q.Offset}
	res.Total, res.NextOffset = paging(total-dupes, q.Offset, q.Limit, len(page))
	return res, nil
}

func (s *shard) searchPlaces(ctx context.Context, q PlaceQuery, op string, want int) ([]ranked[PlaceSummary], int, error) {
	from := "places p"
	var where []string
	var args []any
	if q.Q != "" {
		m := ftsQuery(q.Q, op)
		if m == "" {
			return nil, 0, nil
		}
		from = "places_fts JOIN places p ON p.rowid = places_fts.rowid"
		where = append(where, "places_fts MATCH ?")
		args = append(args, m)
	}
	if q.Group != "" {
		where = append(where, "p.grp = ?")
		args = append(args, q.Group)
	}
	if q.Category != "" {
		where = append(where, "p.rowid IN (SELECT place FROM place_categories WHERE cat = ?)")
		args = append(args, q.Category)
	}
	if q.BBox != nil {
		w, a := bboxSQL(q.BBox, "p.lon", "p.lat")
		where = append(where, w)
		args = append(args, a...)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM "+from+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, nil
	}
	sel, order, limit := placeCols+", 0", "p.confidence DESC, p.name", want
	switch {
	case q.Q != "":
		sel, order = placeCols+", bm25(places_fts, 10.0, 4.0, 1.0)", "9"
		if q.Near != nil {
			limit = min(max(want*5, 200), maxCandidates)
		}
	case q.Near != nil:
		k := math.Pow(math.Cos(q.Near.Lat*math.Pi/180), 2)
		order = fmt.Sprintf("(p.lon - %[1]g) * (p.lon - %[1]g) * %[3]g + (p.lat - %[2]g) * (p.lat - %[2]g)", q.Near.Lon, q.Near.Lat, k)
	}
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d", sel, from, cond, order, limit), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ranked[PlaceSummary]
	for rows.Next() {
		var r placeRow
		var bm float64
		if err := rows.Scan(append(r.dest(), &bm)...); err != nil {
			return nil, 0, err
		}
		v := r.summary(q.Near)
		c := ranked[PlaceSummary]{id: r.id, tie: r.name, v: v}
		switch {
		case q.Q != "":
			score := -bm * nameBoost(r.name, q.Q)
			if q.Near != nil {
				score /= 1 + *v.DistanceM/1000/nearDecayKm
			}
			c.key = -score
		case q.Near != nil:
			c.key = *v.DistanceM
		default:
			c.key = -r.confidence
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// Nearest finds the places of an emergency group nearest a point, within a radius.
func (ix *Index) Nearest(ctx context.Context, q NearestQuery) (*NearestResults, error) {
	if !ValidGroup(q.Group) {
		return nil, invalid("group", "unknown emergency group")
	}
	if q.RadiusM <= 0 {
		q.RadiusM = defaultRadiusM
	}
	q.RadiusM = max(100, min(q.RadiusM, 200000))
	if q.Limit <= 0 {
		q.Limit = 10
	}
	q.Limit = min(q.Limit, 50)
	res := &NearestResults{Group: q.Group, Origin: loc(q.Lat, q.Lon), RadiusM: q.RadiusM, Results: []PlaceSummary{}}
	err := ix.read(func(list []*shard) error {
		res.InCoverage = covers(list, q.Lat, q.Lon)
		if !res.InCoverage {
			return nil
		}
		var all []ranked[PlaceSummary]
		for _, s := range list {
			c, err := s.nearest(ctx, q)
			if err != nil {
				return err
			}
			all = append(all, c...)
		}
		res.Results, _ = mergePage(all, 0, q.Limit)
		return nil
	})
	return res, err
}

func (s *shard) nearest(ctx context.Context, q NearestQuery) ([]ranked[PlaceSummary], error) {
	near := &Point{Lat: q.Lat, Lon: q.Lon}
	r := math.Min(float64(q.RadiusM), 2000)
	for {
		var out []ranked[PlaceSummary]
		within := 0
		for _, w := range windowsAround(q.Lat, q.Lon, r) {
			rows, err := s.db.QueryContext(ctx, `SELECT `+placeCols+` FROM places_rtree t JOIN places p ON p.rowid = t.id
				WHERE t.minx <= ? AND t.maxx >= ? AND t.miny <= ? AND t.maxy >= ? AND t.grp = ?`,
				w.maxx, w.minx, w.maxy, w.miny, q.Group)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var pr placeRow
				if err := rows.Scan(pr.dest()...); err != nil {
					rows.Close()
					return nil, err
				}
				v := pr.summary(near)
				if *v.DistanceM > float64(q.RadiusM) {
					continue
				}
				if *v.DistanceM <= r {
					within++
				}
				out = append(out, ranked[PlaceSummary]{id: pr.id, key: *v.DistanceM, tie: pr.name, v: v})
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
		if within >= q.Limit || r >= float64(q.RadiusM) {
			return out, nil
		}
		r = math.Min(r*4, float64(q.RadiusM))
	}
}

// Place returns a place's details.
func (ix *Index) Place(ctx context.Context, id string) (*Place, error) {
	var res *Place
	err := ix.read(func(list []*shard) error {
		for _, s := range list {
			p, err := s.place(ctx, id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			res = p
			return nil
		}
		return ErrNotFound
	})
	return res, err
}

func (s *shard) place(ctx context.Context, id string) (*Place, error) {
	var r placeRow
	var names, alternates, phones, websites, emails, sources string
	var a AddressParts
	var number, street, unit, postcode, locality, region, country, freeform, brandName, brandWikidata sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT `+placeCols+`, p.names, p.alternates, p.number, p.street, p.unit,
		p.postcode, p.locality, p.region, p.country, p.freeform, p.phones, p.websites, p.emails, p.brand_name,
		p.brand_wikidata, p.sources FROM places p WHERE p.id = ?`, id).Scan(append(r.dest(), &names, &alternates,
		&number, &street, &unit, &postcode, &locality, &region, &country, &freeform, &phones, &websites, &emails,
		&brandName, &brandWikidata, &sources)...)
	if err != nil {
		return nil, err
	}
	p := &Place{PlaceSummary: r.summary(nil), Release: s.release, MapURL: "/#/maps?place=" + url.QueryEscape(r.id)}
	p.Categories = Categories{Primary: p.Category, Alternate: []string{}}
	p.Phones, p.Websites, p.Sources = []string{}, []string{}, []Source{}
	for _, f := range []struct {
		raw string
		v   any
	}{{names, &p.Names}, {alternates, &p.Categories.Alternate}, {phones, &p.Phones}, {websites, &p.Websites},
		{emails, &p.Emails}, {sources, &p.Sources}} {
		if err := json.Unmarshal([]byte(f.raw), f.v); err != nil {
			return nil, fmt.Errorf("place %s: %w", id, err)
		}
	}
	if p.Names.Primary == "" {
		p.Names.Primary = r.name
	}
	if p.Categories.Alternate == nil {
		p.Categories.Alternate = []string{}
	}
	a = AddressParts{Number: strPtr(number), Street: strPtr(street), Unit: strPtr(unit), Postcode: strPtr(postcode),
		Locality: strPtr(locality), Region: strPtr(region), Country: strPtr(country), Freeform: strPtr(freeform)}
	if a != (AddressParts{}) {
		p.Address = &a
	}
	if brandName.Valid || brandWikidata.Valid {
		p.Brand = &Brand{Name: strPtr(brandName), Wikidata: strPtr(brandWikidata)}
	}
	for _, f := range []*[]string{&p.Phones, &p.Websites} {
		if *f == nil {
			*f = []string{}
		}
	}
	if p.Sources == nil {
		p.Sources = []Source{}
	}
	return p, nil
}

// Categories lists the emergency groups and the place categories in the open indexes, most common first.
func (ix *Index) Categories(ctx context.Context) (*PlaceCategories, error) {
	res := &PlaceCategories{}
	err := ix.read(func(list []*shard) error {
		groups := map[string]int{}
		cats := map[string]*CategoryCount{}
		for _, s := range list {
			if err := s.categories(ctx, groups, cats); err != nil {
				return err
			}
		}
		for _, g := range Groups {
			res.Groups = append(res.Groups, GroupCount{ID: g, Title: GroupTitle(g), Count: groups[g]})
		}
		res.Categories = make([]CategoryCount, 0, len(cats))
		for _, c := range cats {
			res.Categories = append(res.Categories, *c)
		}
		slices.SortFunc(res.Categories, func(a, b CategoryCount) int {
			if x := cmp.Compare(b.Count, a.Count); x != 0 {
				return x
			}
			return cmp.Compare(a.ID, b.ID)
		})
		return nil
	})
	return res, err
}

func (s *shard) categories(ctx context.Context, groups map[string]int, cats map[string]*CategoryCount) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, count FROM groups`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return err
		}
		groups[id] += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT id, grp, count FROM categories`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var grp sql.NullString
		var n int
		if err := rows.Scan(&id, &grp, &n); err != nil {
			return err
		}
		c := cats[id]
		if c == nil {
			c = &CategoryCount{ID: id, Title: CategoryTitle(id), Group: strPtr(grp)}
			cats[id] = c
		}
		c.Count += n
	}
	return rows.Err()
}

// ---------- addresses ----------

const addressCols = `a.id, a.number, a.street, a.unit, a.postcode, a.locality, a.region, a.country, a.label, a.lon, a.lat`

type addressRow struct {
	id, label                                                 string
	number, street, unit, postcode, locality, region, country sql.NullString
	lon, lat                                                  float64
}

func (r *addressRow) dest() []any {
	return []any{&r.id, &r.number, &r.street, &r.unit, &r.postcode, &r.locality, &r.region, &r.country, &r.label, &r.lon, &r.lat}
}

func (r *addressRow) address(near *Point) Address {
	a := Address{
		AddressParts: AddressParts{Number: strPtr(r.number), Street: strPtr(r.street), Unit: strPtr(r.unit),
			Postcode: strPtr(r.postcode), Locality: strPtr(r.locality), Region: strPtr(r.region), Country: strPtr(r.country)},
		ID: r.id, Label: r.label, Location: loc(r.lat, r.lon),
	}
	if near != nil {
		a.DistanceM = ptr(round(Haversine(near.Lat, near.Lon, r.lat, r.lon), 1))
	}
	return a
}

// SearchAddresses finds street addresses.
func (ix *Index) SearchAddresses(ctx context.Context, q AddressQuery) (*AddressResults, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Q == "" {
		return nil, invalid("q", "is required")
	}
	q.Limit, q.Offset = normPage(q.Limit, q.Offset)
	var res *AddressResults
	err := ix.read(func(list []*shard) error {
		var with []*shard
		for _, s := range list {
			if s.addresses {
				with = append(with, s)
			}
		}
		if len(with) == 0 {
			return ErrNoAddresses
		}
		var err error
		res, err = searchAddresses(ctx, with, q, "AND")
		if err == nil && res.Total == 0 && len(Tokens(q.Q)) > 1 {
			res, err = searchAddresses(ctx, with, q, "OR")
		}
		return err
	})
	return res, err
}

func searchAddresses(ctx context.Context, list []*shard, q AddressQuery, op string) (*AddressResults, error) {
	want := q.Offset + q.Limit
	var all []ranked[Address]
	total := 0
	for _, s := range list {
		c, n, err := s.searchAddresses(ctx, q, op, want)
		if err != nil {
			return nil, err
		}
		all = append(all, c...)
		total += n
	}
	page, dupes := mergePage(all, q.Offset, q.Limit)
	res := &AddressResults{Results: page, Offset: q.Offset}
	res.Total, res.NextOffset = paging(total-dupes, q.Offset, q.Limit, len(page))
	return res, nil
}

func (s *shard) searchAddresses(ctx context.Context, q AddressQuery, op string, want int) ([]ranked[Address], int, error) {
	m := ftsQuery(q.Q, op)
	if m == "" {
		return nil, 0, nil
	}
	cond := " WHERE addresses_fts MATCH ?"
	args := []any{m}
	if q.BBox != nil {
		w, a := bboxSQL(q.BBox, "a.lon", "a.lat")
		cond += " AND " + w
		args = append(args, a...)
	}
	from := "addresses_fts JOIN addresses a ON a.rowid = addresses_fts.rowid"
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM "+from+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, nil
	}
	limit := want
	if q.Near != nil {
		limit = min(max(want*5, 200), maxCandidates)
	}
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT %s, bm25(addresses_fts) FROM %s%s ORDER BY 12 LIMIT %d",
		addressCols, from, cond, limit), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ranked[Address]
	for rows.Next() {
		var r addressRow
		var bm float64
		if err := rows.Scan(append(r.dest(), &bm)...); err != nil {
			return nil, 0, err
		}
		a := r.address(q.Near)
		score := -bm
		if q.Near != nil {
			score /= 1 + *a.DistanceM/1000/nearDecayKm
		}
		out = append(out, ranked[Address]{id: r.id, key: -score, tie: r.label, v: a})
	}
	return out, total, rows.Err()
}

func (s *shard) nearestAddress(ctx context.Context, lat, lon float64, radius int) (*Address, error) {
	var best *Address
	near := &Point{Lat: lat, Lon: lon}
	for _, w := range windowsAround(lat, lon, float64(radius)) {
		rows, err := s.db.QueryContext(ctx, `SELECT `+addressCols+` FROM addresses_rtree t JOIN addresses a ON a.rowid = t.id
			WHERE t.minx <= ? AND t.maxx >= ? AND t.miny <= ? AND t.maxy >= ?`, w.maxx, w.minx, w.maxy, w.miny)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var r addressRow
			if err := rows.Scan(r.dest()...); err != nil {
				rows.Close()
				return nil, err
			}
			a := r.address(near)
			if *a.DistanceM <= float64(radius) && (best == nil || *a.DistanceM < *best.DistanceM) {
				best = &a
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return best, nil
}

// ---------- divisions ----------

const divisionCols = `d.id, d.name, d.subtype, d.country, d.region, d.population, d.lon, d.lat, d.bbox, d.parents`

type divisionRow struct {
	id, name, subtype, country, bbox, parents string
	region                                    sql.NullString
	population                                sql.NullInt64
	lon, lat                                  float64
}

func (r *divisionRow) dest() []any {
	return []any{&r.id, &r.name, &r.subtype, &r.country, &r.region, &r.population, &r.lon, &r.lat, &r.bbox, &r.parents}
}

func (r *divisionRow) division(near *Point) (Division, error) {
	d := Division{ID: r.id, Name: r.name, Subtype: r.subtype, Country: r.country, Region: strPtr(r.region),
		Location: loc(r.lat, r.lon), Parents: []DivisionRef{}}
	if err := json.Unmarshal([]byte(r.bbox), &d.BBox); err != nil {
		return d, fmt.Errorf("division %s bbox: %w", r.id, err)
	}
	if err := json.Unmarshal([]byte(r.parents), &d.Parents); err != nil {
		return d, fmt.Errorf("division %s parents: %w", r.id, err)
	}
	if d.Parents == nil {
		d.Parents = []DivisionRef{}
	}
	if near != nil {
		d.DistanceM = ptr(round(Haversine(near.Lat, near.Lon, r.lat, r.lon), 1))
	}
	return d, nil
}

// SearchDivisions finds countries, regions, counties, towns and neighbourhoods by name.
func (ix *Index) SearchDivisions(ctx context.Context, q DivisionQuery) (*DivisionResults, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Q == "" {
		return nil, invalid("q", "is required")
	}
	if q.Subtype != "" && !ValidSubtype(q.Subtype) {
		return nil, invalid("subtype", "unknown division subtype")
	}
	q.Limit, q.Offset = normPage(q.Limit, q.Offset)
	var res *DivisionResults
	err := ix.read(func(list []*shard) error {
		var err error
		res, err = searchDivisions(ctx, list, q, "AND")
		if err == nil && res.Total == 0 && len(Tokens(q.Q)) > 1 {
			res, err = searchDivisions(ctx, list, q, "OR")
		}
		return err
	})
	return res, err
}

func searchDivisions(ctx context.Context, list []*shard, q DivisionQuery, op string) (*DivisionResults, error) {
	want := q.Offset + q.Limit
	var all []ranked[Division]
	total := 0
	for _, s := range list {
		c, n, err := s.searchDivisions(ctx, q, op, want)
		if err != nil {
			return nil, err
		}
		all = append(all, c...)
		total += n
	}
	page, dupes := mergePage(all, q.Offset, q.Limit)
	res := &DivisionResults{Results: page, Offset: q.Offset}
	res.Total, res.NextOffset = paging(total-dupes, q.Offset, q.Limit, len(page))
	return res, nil
}

func (s *shard) searchDivisions(ctx context.Context, q DivisionQuery, op string, want int) ([]ranked[Division], int, error) {
	m := ftsQuery(q.Q, op)
	if m == "" {
		return nil, 0, nil
	}
	cond := " WHERE divisions_fts MATCH ?"
	args := []any{m}
	if q.Subtype != "" {
		cond += " AND d.subtype = ?"
		args = append(args, q.Subtype)
	}
	from := "divisions_fts JOIN divisions d ON d.rowid = divisions_fts.rowid"
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM "+from+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, nil
	}
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT %s, bm25(divisions_fts, 4.0, 1.0) FROM %s%s ORDER BY 11 LIMIT %d",
		divisionCols, from, cond, min(max(want*5, 200), maxCandidates)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ranked[Division]
	for rows.Next() {
		var r divisionRow
		var bm float64
		if err := rows.Scan(append(r.dest(), &bm)...); err != nil {
			return nil, 0, err
		}
		d, err := r.division(q.Near)
		if err != nil {
			return nil, 0, err
		}
		score := -bm * nameBoost(r.name, q.Q) * divisionImportance(r.subtype, r.population.Int64)
		if q.Near != nil {
			score /= 1 + *d.DistanceM/1000/divisionDecay
		}
		out = append(out, ranked[Division]{id: r.id, key: -score, tie: r.name, v: d})
	}
	return out, total, rows.Err()
}

func divisionImportance(subtype string, population int64) float64 {
	size := float64(len(DivisionSubtypes)-SubtypeRank(subtype)) / float64(len(DivisionSubtypes))
	return 1 + 0.5*size + math.Log10(1+float64(max(population, 0)))/10
}

// ---------- reverse ----------

// Reverse returns the nearest address within radiusM and the divisions that contain a point, smallest first.
func (ix *Index) Reverse(ctx context.Context, lat, lon float64, radiusM int) (*ReverseResult, error) {
	if radiusM <= 0 {
		radiusM = 200
	}
	radiusM = max(10, min(radiusM, 2000))
	res := &ReverseResult{Location: loc(lat, lon), Divisions: []Division{}}
	err := ix.read(func(list []*shard) error {
		res.InCoverage = covers(list, lat, lon)
		type found struct {
			d    Division
			area float64
		}
		var divs []found
		seen := map[string]bool{}
		for _, s := range list {
			if s.addresses {
				a, err := s.nearestAddress(ctx, lat, lon, radiusM)
				if err != nil {
					return err
				}
				if a != nil && (res.Address == nil || *a.DistanceM < *res.Address.DistanceM) {
					res.Address = a
				}
			}
			ds, err := s.containing(ctx, lat, lon)
			if err != nil {
				return err
			}
			for _, d := range ds {
				if seen[d.ID] {
					continue
				}
				seen[d.ID] = true
				b := d.BBox
				w := b[2] - b[0]
				if w < 0 {
					w += 360
				}
				divs = append(divs, found{d, w * (b[3] - b[1])})
			}
		}
		slices.SortStableFunc(divs, func(a, b found) int {
			if x := cmp.Compare(SubtypeRank(b.d.Subtype), SubtypeRank(a.d.Subtype)); x != 0 {
				return x
			}
			return cmp.Compare(a.area, b.area)
		})
		for _, f := range divs {
			res.Divisions = append(res.Divisions, f.d)
		}
		return nil
	})
	return res, err
}

func (s *shard) containing(ctx context.Context, lat, lon float64) ([]Division, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+divisionCols+`, d.area FROM divisions_rtree t JOIN divisions d ON d.rowid = t.id
		WHERE t.minx <= ? AND t.maxx >= ? AND t.miny <= ? AND t.maxy >= ?`, lon, lon, lat, lat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Division
	pt := orb.Point{lon, lat}
	for rows.Next() {
		var r divisionRow
		var area []byte
		if err := rows.Scan(append(r.dest(), &area)...); err != nil {
			return nil, err
		}
		if len(area) == 0 {
			continue
		}
		g, err := wkb.Unmarshal(area)
		if err != nil {
			return nil, fmt.Errorf("division %s area: %w", r.id, err)
		}
		if !geomContains(g, pt) {
			continue
		}
		d, err := r.division(nil)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func geomContains(g orb.Geometry, pt orb.Point) bool {
	switch v := g.(type) {
	case orb.Polygon:
		return planar.PolygonContains(v, pt)
	case orb.MultiPolygon:
		return planar.MultiPolygonContains(v, pt)
	case orb.Collection:
		for _, c := range v {
			if geomContains(c, pt) {
				return true
			}
		}
	}
	return false
}
