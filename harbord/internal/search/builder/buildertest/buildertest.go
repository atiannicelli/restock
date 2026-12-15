// Package buildertest writes small Overture-shaped GeoParquet fixtures of central Boston and builds search indexes from
// them, for tests that must not touch the network.
package buildertest

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
)

// Region is the fixtures' region: a bounding box over central Boston.
var Region = model.Region{ID: "test-boston", Name: "Central Boston", BBox: [4]float64{-71.10, 42.33, -71.00, 42.40}}

// EastRegion has Region's bounding box but a polygon covering only its part east of longitude -71.065.
var EastRegion = model.Region{ID: "test-boston-east", Name: "East Boston", BBox: Region.BBox,
	Geometry: []byte(`{"type":"Polygon","coordinates":[[[-71.065,42.33],[-71.0,42.33],[-71.0,42.4],[-71.065,42.4],[-71.065,42.33]]]}`)}

// Types are every type the builder reads.
var Types = []string{"places/place", "addresses/address", "divisions/division"}

// GERS ids of fixture features.
const (
	PlaceMGH     = "00000001-0000-4000-8000-000000000001"
	PlaceCVS     = "00000001-0000-4000-8000-000000000002"
	PlaceCafe    = "00000001-0000-4000-8000-000000000003"
	PlaceFire    = "00000001-0000-4000-8000-000000000004"
	PlaceClosed  = "00000001-0000-4000-8000-000000000005"
	PlaceLowConf = "00000001-0000-4000-8000-000000000006"
	PlaceOutside = "00000001-0000-4000-8000-000000000007"
	PlaceNoName  = "00000001-0000-4000-8000-000000000008"
	PlaceStar    = "00000001-0000-4000-8000-000000000009"
	PlaceTufts   = "00000001-0000-4000-8000-000000000010"
	PlaceShell   = "00000001-0000-4000-8000-000000000011"
	PlaceInn     = "00000001-0000-4000-8000-000000000012"

	AddressFruit    = "00000002-0000-4000-8000-000000000001"
	AddressBeacon1  = "00000002-0000-4000-8000-000000000002"
	AddressBeacon24 = "00000002-0000-4000-8000-000000000003"
	AddressOutside  = "00000002-0000-4000-8000-000000000004"
	AddressEmpty    = "00000002-0000-4000-8000-000000000005"
	AddressOBrien   = "00000002-0000-4000-8000-000000000006"

	DivisionUS          = "00000003-0000-4000-8000-000000000001"
	DivisionMA          = "00000003-0000-4000-8000-000000000002"
	DivisionBoston      = "00000003-0000-4000-8000-000000000003"
	DivisionBeaconHill  = "00000003-0000-4000-8000-000000000004"
	DivisionCharlestown = "00000003-0000-4000-8000-000000000005"
	DivisionCambridge   = "00000003-0000-4000-8000-000000000006"
	DivisionWorcester   = "00000003-0000-4000-8000-000000000007"
)

// Fixture coordinates tests query with.
var (
	MGH     = orb.Point{-71.0686, 42.3626}
	CVS     = orb.Point{-71.0626, 42.3537}
	Beacon1 = orb.Point{-71.0603, 42.3580}
)

type placeFx struct {
	id, name   string
	common     map[string]string
	conf       float64
	primary    string
	hierarchy  []string
	alternates []string
	basic      string
	status     string
	addr       []string // freeform, locality, postcode, region, country
	phones     []string
	websites   []string
	brand      []string // wikidata, name
	pt         orb.Point
}

var places = []placeFx{
	{id: PlaceMGH, name: "Massachusetts General Hospital", common: map[string]string{"es": "Hospital General de Massachusetts"},
		conf: 0.98, primary: "general_hospital", hierarchy: []string{"health_care", "hospital", "general_hospital"},
		alternates: []string{"emergency_room", "general_hospital"}, basic: "hospital",
		addr: []string{"55 Fruit St", "Boston", "02114", "MA", "US"}, phones: []string{"+16177262000"},
		websites: []string{"https://www.massgeneral.org/"}, pt: MGH},
	{id: PlaceCVS, name: "CVS Pharmacy", conf: 0.9, primary: "pharmacy", hierarchy: []string{"health_care", "pharmacy"},
		basic: "pharmacy", addr: []string{"587 Washington St", "Boston", "02111", "MA", "US"},
		brand: []string{"Q2078880", "CVS Pharmacy"}, pt: CVS},
	{id: PlaceCafe, name: "Joe's Café", common: map[string]string{"fr": "Café de Joe"}, conf: 0.8, primary: "cafe",
		hierarchy: []string{"food_and_drink", "beverage_shop", "cafe"}, basic: "cafe", pt: orb.Point{-71.0570, 42.3601}},
	{id: PlaceFire, name: "Boston Fire Department Engine 10", conf: 0.85, primary: "fire_station",
		hierarchy: []string{"public_service_and_government", "fire_station"}, basic: "fire_station",
		pt: orb.Point{-71.0560, 42.3570}},
	{id: PlaceClosed, name: "Old Corner Pharmacy", conf: 0.9, primary: "pharmacy", status: "permanently_closed",
		pt: orb.Point{-71.0600, 42.3600}},
	{id: PlaceLowConf, name: "Ghost Diner", conf: 0.2, primary: "restaurant", pt: orb.Point{-71.0590, 42.3590}},
	{id: PlaceOutside, name: "Harvard Square Pharmacy", conf: 0.9, primary: "pharmacy", pt: orb.Point{-71.1190, 42.3730}},
	{id: PlaceNoName, conf: 0.9, primary: "pharmacy", pt: orb.Point{-71.0610, 42.3610}},
	{id: PlaceStar, name: "Star Market", conf: 0.9, primary: "supermarket",
		hierarchy: []string{"shopping", "food_and_beverage_store", "grocery_store", "supermarket"}, basic: "grocery_store",
		pt: orb.Point{-71.0700, 42.3500}},
	{id: PlaceTufts, name: "Tufts Medical Center", conf: 0.95, primary: "general_hospital",
		hierarchy: []string{"health_care", "hospital", "general_hospital"}, basic: "hospital",
		addr: []string{"800 Washington St", "Boston", "02111", "MA", "US"}, pt: orb.Point{-71.0630, 42.3496}},
}

// legacyPlaces use the older categories column and WKB geometry.
var legacyPlaces = []placeFx{
	{id: PlaceShell, name: "Shell", conf: 0.7, primary: "gas_station", alternates: []string{"convenience_store"},
		pt: orb.Point{-71.0750, 42.3450}},
	{id: PlaceInn, name: "Pine Street Inn", conf: 0.8, primary: "homeless_shelter", pt: orb.Point{-71.0665, 42.3445}},
	{id: PlaceMGH, name: "MGH duplicate", conf: 0.9, primary: "hospital", pt: MGH},
}

type addressFx struct {
	id, number, street, unit, postcode, city string
	levels                                   []string
	pt                                       orb.Point
}

var addresses = []addressFx{
	{id: AddressFruit, number: "55", street: "Fruit Street", postcode: "02114", levels: []string{"MA", "Boston"},
		pt: orb.Point{-71.0690, 42.3630}},
	{id: AddressBeacon1, number: "1", street: "Beacon St", postcode: "02108", levels: []string{"MA", "Boston"}, pt: Beacon1},
	{id: AddressBeacon24, number: "24", street: "Beacon St", unit: "Apt 2", postcode: "02108",
		levels: []string{"MA", "Boston"}, pt: orb.Point{-71.0620, 42.3578}},
	{id: AddressOutside, number: "1", street: "Massachusetts Ave", postcode: "02138", levels: []string{"MA", "Cambridge"},
		pt: orb.Point{-71.1190, 42.3730}},
	{id: AddressEmpty, postcode: "02114", levels: []string{"MA", "Boston"}, pt: orb.Point{-71.0650, 42.3620}},
	{id: AddressOBrien, number: "100", street: "Monsignor O'Brien Hwy", postcode: "02141", city: "Cambridge",
		levels: []string{"MA", "Cambridge"}, pt: orb.Point{-71.0760, 42.3700}},
}

type divisionFx struct {
	id, name, subtype, region string
	common                    map[string]string
	population                int64
	hierarchy                 []string
	pt                        orb.Point
}

var divisions = []divisionFx{
	{id: DivisionUS, name: "United States", subtype: "country", population: 331000000, pt: orb.Point{-98.5, 39.8}},
	{id: DivisionMA, name: "Massachusetts", subtype: "region", region: "US-MA", population: 7000000,
		hierarchy: []string{DivisionUS, DivisionMA}, pt: orb.Point{-71.8, 42.25}},
	{id: DivisionBoston, name: "Boston", subtype: "locality", region: "US-MA", common: map[string]string{"zh": "波士顿"},
		population: 675647, hierarchy: []string{DivisionUS, DivisionMA, DivisionBoston}, pt: orb.Point{-71.0589, 42.3601}},
	{id: DivisionBeaconHill, name: "Beacon Hill", subtype: "neighborhood", region: "US-MA",
		hierarchy: []string{DivisionUS, DivisionMA, DivisionBoston, DivisionBeaconHill}, pt: orb.Point{-71.0670, 42.3588}},
	{id: DivisionCharlestown, name: "Charlestown", subtype: "neighborhood", region: "US-MA",
		hierarchy: []string{DivisionUS, DivisionMA, DivisionBoston, DivisionCharlestown}, pt: orb.Point{-71.0631, 42.3782}},
	{id: DivisionCambridge, name: "Cambridge", subtype: "locality", region: "US-MA", population: 118403,
		hierarchy: []string{DivisionUS, DivisionMA, DivisionCambridge}, pt: orb.Point{-71.1097, 42.3736}},
	{id: DivisionWorcester, name: "Worcester", subtype: "locality", region: "US-MA",
		hierarchy: []string{DivisionUS, DivisionMA, DivisionWorcester}, pt: orb.Point{-71.80, 42.26}},
}

type areaFx struct {
	division, name, subtype, class, region string
	land                                   bool
	box                                    [4]float64
}

var areas = []areaFx{
	{division: DivisionUS, name: "United States", subtype: "country", class: "land", land: true, box: [4]float64{-125, 24, -66, 49}},
	{division: DivisionMA, name: "Massachusetts", subtype: "region", class: "land", region: "US-MA", land: true,
		box: [4]float64{-73.5, 41.2, -69.9, 42.9}},
	{division: DivisionBoston, name: "Boston", subtype: "locality", class: "land", region: "US-MA", land: true,
		box: [4]float64{-71.075, 42.30, -70.98, 42.40}},
	{division: DivisionBoston, name: "Boston", subtype: "locality", class: "maritime", region: "US-MA",
		box: [4]float64{-71.0, 42.30, -70.9, 42.40}},
	{division: DivisionBeaconHill, name: "Beacon Hill", subtype: "neighborhood", class: "land", region: "US-MA", land: true,
		box: [4]float64{-71.0730, 42.3550, -71.0600, 42.3620}},
	{division: DivisionCambridge, name: "Cambridge", subtype: "locality", class: "land", region: "US-MA", land: true,
		box: [4]float64{-71.16, 42.35, -71.075, 42.40}},
	{division: DivisionWorcester, name: "Worcester", subtype: "locality", class: "land", region: "US-MA", land: true,
		box: [4]float64{-71.88, 42.21, -71.73, 42.34}},
}

// Write writes the fixture GeoParquet files into dir and returns their paths by collection.
func Write(t testing.TB, dir string) map[string][]string {
	t.Helper()
	db := openDuckDB(t)
	out := map[string][]string{}
	write := func(coll, name, ddl string, rows []string) {
		t.Helper()
		path := filepath.Join(dir, name)
		exec(t, db, "DROP TABLE IF EXISTS fx")
		exec(t, db, "CREATE TABLE fx ("+ddl+")")
		for _, r := range rows {
			exec(t, db, "INSERT INTO fx VALUES ("+r+")")
		}
		exec(t, db, "COPY fx TO "+lit(path)+" (FORMAT parquet)")
		out[coll] = append(out[coll], path)
	}

	var rows []string
	for _, p := range places {
		rows = append(rows, strings.Join([]string{lit(p.id), geom(p.pt, true), bbox(p.pt.Bound()), sources("meta", p.id),
			namesLit(p.name, p.common), num(p.conf), list(p.websites), list(nil), list(nil), list(p.phones), brandLit(p.brand),
			addrLit(p.addr), lit(p.status), lit(p.basic), taxonomyLit(p), lit("places"), lit("place")}, ", "))
	}
	write(builder.Place, "place-0.parquet", placeDDL, rows)

	rows = rows[:0]
	for _, p := range legacyPlaces {
		cats := fmt.Sprintf(`{'primary': %s, 'alternate': %s}`, lit(p.primary), list(p.alternates))
		rows = append(rows, strings.Join([]string{lit(p.id), geom(p.pt, false), bbox(p.pt.Bound()),
			sources("meta", p.id), namesLit(p.name, p.common), num(p.conf), cats, addrLit(p.addr)}, ", "))
	}
	write(builder.Place, "place-1.parquet", legacyPlaceDDL, rows)

	rows = rows[:0]
	for _, a := range addresses {
		levels := make([]string, len(a.levels))
		for i, l := range a.levels {
			levels[i] = "{'value': " + lit(l) + "}"
		}
		rows = append(rows, strings.Join([]string{lit(a.id), geom(a.pt, true), bbox(a.pt.Bound()), lit("US"),
			lit(a.postcode), lit(a.street), lit(a.number), lit(a.unit), "[" + strings.Join(levels, ", ") + "]",
			lit(a.city), sources("OpenAddresses/MA", a.id)}, ", "))
	}
	write(builder.Address, "address-0.parquet", addressDDL, rows)

	rows = rows[:0]
	for _, d := range divisions {
		var h []string
		for _, id := range d.hierarchy {
			f := findDivision(id)
			h = append(h, fmt.Sprintf(`{'division_id': %s, 'subtype': %s, 'name': %s}`, lit(f.id), lit(f.subtype), lit(f.name)))
		}
		hier := "[]"
		if len(h) > 0 {
			hier = "[[" + strings.Join(h, ", ") + "]]"
		}
		pop := "NULL"
		if d.population > 0 {
			pop = fmt.Sprint(d.population)
		}
		rows = append(rows, strings.Join([]string{lit(d.id), geom(d.pt, true), bbox(d.pt.Bound()), lit("US"),
			lit(d.subtype), namesLit(d.name, d.common), lit(d.region), pop, hier}, ", "))
	}
	write(builder.Division, "division-0.parquet", divisionDDL, rows)

	rows = rows[:0]
	for i, a := range areas {
		poly := rect(a.box)
		rows = append(rows, strings.Join([]string{lit(fmt.Sprintf("00000004-0000-4000-8000-%012d", i+1)), geom(poly, true),
			bbox(poly.Bound()), lit("US"), lit(a.subtype), lit(a.class), namesLit(a.name, nil), fmt.Sprint(a.land),
			lit(a.region), lit(a.division)}, ", "))
	}
	write(builder.DivisionArea, "division_area-0.parquet", areaDDL, rows)
	return out
}

// WriteIndex writes a STAC item index (collections.parquet) listing files, with asset hrefs made by href, and returns
// its path.
func WriteIndex(t testing.TB, dir string, files map[string][]string, href func(path string) string) string {
	t.Helper()
	db := openDuckDB(t)
	exec(t, db, `CREATE TABLE idx (collection VARCHAR, id VARCHAR, num_rows BIGINT, num_row_groups BIGINT,
		bbox STRUCT(xmin DOUBLE, ymin DOUBLE, xmax DOUBLE, ymax DOUBLE),
		assets STRUCT(aws STRUCT(href VARCHAR, "file:size" BIGINT, alternate STRUCT(s3 STRUCT(href VARCHAR))),
			azure STRUCT(href VARCHAR)))`)
	colls := make([]string, 0, len(files))
	for c := range files {
		colls = append(colls, c)
	}
	sort.Strings(colls)
	for _, c := range colls {
		for i, f := range files[c] {
			fi, err := os.Stat(f)
			if err != nil {
				t.Fatal(err)
			}
			h := href(f)
			exec(t, db, fmt.Sprintf(`INSERT INTO idx SELECT %s, %s, count(*), 1,
				{'xmin': min(bbox.xmin), 'ymin': min(bbox.ymin), 'xmax': max(bbox.xmax), 'ymax': max(bbox.ymax)},
				{'aws': {'href': %s, 'file:size': %d, 'alternate': {'s3': {'href': %s}}}, 'azure': {'href': %s}}
				FROM read_parquet(%s)`, lit(c), lit(fmt.Sprintf("%s-%d", c, i)), lit(h), fi.Size(), lit(h), lit(h), lit(f)))
		}
	}
	path := filepath.Join(dir, "collections.parquet")
	exec(t, db, "COPY idx TO "+lit(path)+" (FORMAT parquet)")
	return path
}

// Build writes the fixtures into a temporary directory and builds a search index of region from them into dir,
// without the DuckDB spatial extension unless opts says otherwise. It returns the index path and the build stats.
func Build(t testing.TB, dir string, region model.Region, opts func(*builder.Options)) (string, *builder.Stats) {
	t.Helper()
	o := builder.Options{
		Release: "2026-11-18.0", Region: &region, Types: Types, Files: Write(t, t.TempDir()), MinConfidence: 0.5,
		Out: filepath.Join(dir, "search.sqlite"), Spatial: "off", Threads: 2, MemoryLimit: "512MB",
	}
	if opts != nil {
		opts(&o)
	}
	st, err := builder.Build(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return o.Out, st
}

func openDuckDB(t testing.TB) *sql.DB {
	t.Helper()
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func exec(t testing.TB, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func findDivision(id string) divisionFx {
	for _, d := range divisions {
		if d.id == id {
			return d
		}
	}
	panic("no fixture division " + id)
}

const (
	bboxType  = `bbox STRUCT(xmin DOUBLE, xmax DOUBLE, ymin DOUBLE, ymax DOUBLE)`
	namesType = `names STRUCT("primary" VARCHAR, common MAP(VARCHAR, VARCHAR), rules STRUCT(variant VARCHAR, language VARCHAR, value VARCHAR)[])`
	srcType   = `sources STRUCT(property VARCHAR, dataset VARCHAR, license VARCHAR, record_id VARCHAR, update_time VARCHAR, confidence DOUBLE)[]`

	placeDDL = `id VARCHAR, geometry GEOMETRY, ` + bboxType + `, ` + srcType + `, ` + namesType + `, confidence DOUBLE,
		websites VARCHAR[], socials VARCHAR[], emails VARCHAR[], phones VARCHAR[],
		brand STRUCT(wikidata VARCHAR, names STRUCT("primary" VARCHAR, common MAP(VARCHAR, VARCHAR), rules STRUCT(variant VARCHAR, language VARCHAR, value VARCHAR)[])),
		addresses STRUCT(freeform VARCHAR, locality VARCHAR, postcode VARCHAR, region VARCHAR, country VARCHAR)[],
		operating_status VARCHAR, basic_category VARCHAR,
		taxonomy STRUCT("primary" VARCHAR, hierarchy VARCHAR[], alternates VARCHAR[]), theme VARCHAR, type VARCHAR`
	legacyPlaceDDL = `id VARCHAR, geometry BLOB, ` + bboxType + `, ` + srcType + `, ` + namesType + `, confidence DOUBLE,
		categories STRUCT("primary" VARCHAR, alternate VARCHAR[]),
		addresses STRUCT(freeform VARCHAR, locality VARCHAR, postcode VARCHAR, region VARCHAR, country VARCHAR)[]`
	addressDDL = `id VARCHAR, geometry GEOMETRY, ` + bboxType + `, country VARCHAR, postcode VARCHAR, street VARCHAR,
		number VARCHAR, unit VARCHAR, address_levels STRUCT(value VARCHAR)[], postal_city VARCHAR, ` + srcType
	divisionDDL = `id VARCHAR, geometry GEOMETRY, ` + bboxType + `, country VARCHAR, subtype VARCHAR, ` + namesType + `,
		region VARCHAR, population INTEGER,
		hierarchies STRUCT(division_id VARCHAR, subtype VARCHAR, name VARCHAR)[][]`
	areaDDL = `id VARCHAR, geometry GEOMETRY, ` + bboxType + `, country VARCHAR, subtype VARCHAR, class VARCHAR, ` + namesType + `,
		is_land BOOLEAN, region VARCHAR, division_id VARCHAR`
)

func lit(s string) string {
	if s == "" {
		return "NULL"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func num(f float64) string { return fmt.Sprint(f) }

func list(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = lit(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func mapLit(m map[string]string) string {
	if len(m) == 0 {
		return "NULL"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = lit(k) + ": " + lit(m[k])
	}
	return "MAP {" + strings.Join(parts, ", ") + "}"
}

func namesLit(primary string, common map[string]string) string {
	if primary == "" {
		return "NULL"
	}
	return fmt.Sprintf(`{'primary': %s, 'common': %s, 'rules': NULL}`, lit(primary), mapLit(common))
}

func brandLit(b []string) string {
	if len(b) == 0 {
		return "NULL"
	}
	return fmt.Sprintf(`{'wikidata': %s, 'names': %s}`, lit(b[0]), namesLit(b[1], nil))
}

func addrLit(a []string) string {
	if len(a) == 0 {
		return "[]"
	}
	return fmt.Sprintf(`[{'freeform': %s, 'locality': %s, 'postcode': %s, 'region': %s, 'country': %s}]`,
		lit(a[0]), lit(a[1]), lit(a[2]), lit(a[3]), lit(a[4]))
}

func taxonomyLit(p placeFx) string {
	if p.primary == "" {
		return "NULL"
	}
	return fmt.Sprintf(`{'primary': %s, 'hierarchy': %s, 'alternates': %s}`, lit(p.primary), list(p.hierarchy), list(p.alternates))
}

func sources(dataset, record string) string {
	return fmt.Sprintf(`[{'property': '', 'dataset': %s, 'license': NULL, 'record_id': %s, 'update_time': NULL, 'confidence': NULL}]`,
		lit(dataset), lit(record))
}

func bbox(b orb.Bound) string {
	return fmt.Sprintf(`{'xmin': %v, 'xmax': %v, 'ymin': %v, 'ymax': %v}`, b.Min[0], b.Max[0], b.Min[1], b.Max[1])
}

func geom(g orb.Geometry, typed bool) string {
	b, err := wkb.Marshal(g)
	if err != nil {
		panic(err)
	}
	h := "from_hex('" + hex.EncodeToString(b) + "')"
	if typed {
		return "st_geomfromwkb(" + h + ")"
	}
	return h
}

func rect(b [4]float64) orb.Polygon {
	return orb.Polygon{{{b[0], b[1]}, {b[2], b[1]}, {b[2], b[3]}, {b[0], b[3]}, {b[0], b[1]}}}
}
