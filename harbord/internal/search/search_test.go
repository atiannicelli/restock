package search_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
	fx "github.com/atiannicelli/snug-harbor/harbord/internal/search/builder/buildertest"
)

var quiet = slog.New(slog.DiscardHandler)

func open(t *testing.T, region model.Region, opts func(*builder.Options)) *search.Index {
	t.Helper()
	path, _ := fx.Build(t, t.TempDir(), region, opts)
	ix := search.NewIndex(quiet)
	if err := ix.Open("stk_a", path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.CloseAll() })
	return ix
}

func placeIDs(rs []search.PlaceSummary) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func invalidParam(t *testing.T, err error, param string) {
	t.Helper()
	var p *problem.Error
	if !errors.As(err, &p) || p.Status != 422 || !strings.Contains(err.Error(), param) {
		t.Errorf("want invalid %s, got %v", param, err)
	}
}

func TestSearchPlaces(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	first := func(q search.PlaceQuery, want string) *search.PlaceResults {
		t.Helper()
		res, err := ix.SearchPlaces(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Results) == 0 || res.Results[0].ID != want {
			t.Errorf("%+v: got %v, want %s first", q, placeIDs(res.Results), want)
		}
		return res
	}
	res := first(search.PlaceQuery{Q: "mass gen"}, fx.PlaceMGH)
	mgh := res.Results[0]
	if *mgh.Category != "general_hospital" || *mgh.CategoryTitle != "General hospital" || *mgh.Group != "hospital" ||
		*mgh.AddressLine != "55 Fruit St, Boston, MA 02114" || mgh.Confidence != 0.98 || mgh.DistanceM != nil ||
		mgh.Location != (search.Location{Lat: 42.3626, Lon: -71.0686}) {
		t.Errorf("MGH summary %+v", mgh)
	}
	first(search.PlaceQuery{Q: "General Hospital"}, fx.PlaceMGH)
	for _, q := range []string{"joes", "Joe's", "cafe", "CAFÉ de"} {
		first(search.PlaceQuery{Q: q}, fx.PlaceCafe)
	}
	first(search.PlaceQuery{Q: "pharm"}, fx.PlaceCVS)
	first(search.PlaceQuery{Q: "engine 10"}, fx.PlaceFire)
	first(search.PlaceQuery{Q: "shelter"}, fx.PlaceInn)
	// No place matches every word, so any word will do.
	first(search.PlaceQuery{Q: "tufts xyzzy"}, fx.PlaceTufts)

	none, err := ix.SearchPlaces(ctx, search.PlaceQuery{Q: "ghost diner"})
	if err != nil || none.Total != 0 || len(none.Results) != 0 || none.NextOffset != nil {
		t.Errorf("excluded places found: %+v %v", none, err)
	}

	near := &search.Point{Lat: 42.3496, Lon: -71.0630}
	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital", Near: near})
	if err != nil {
		t.Fatal(err)
	}
	if got := placeIDs(res.Results); !slices.Equal(got, []string{fx.PlaceTufts, fx.PlaceMGH}) || res.Total != 2 {
		t.Errorf("hospitals near Tufts = %v (total %d)", got, res.Total)
	}
	if d := *res.Results[1].DistanceM; d < 1400 || d > 1600 || *res.Results[1].BearingDeg > 360 {
		t.Errorf("MGH from Tufts: %v m, %v°", d, *res.Results[1].BearingDeg)
	}

	page, err := ix.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital", Limit: 1})
	if err != nil || page.Total != 2 || len(page.Results) != 1 || page.Results[0].ID != fx.PlaceMGH || page.NextOffset == nil || *page.NextOffset != 1 {
		t.Fatalf("page 1: %+v %v", page, err)
	}
	page, err = ix.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital", Limit: 1, Offset: 1})
	if err != nil || page.Total != 2 || page.Results[0].ID != fx.PlaceTufts || page.NextOffset != nil || page.Offset != 1 {
		t.Fatalf("page 2: %+v %v", page, err)
	}

	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Category: "pharmacy"})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceCVS}) {
		t.Errorf("pharmacy category: %+v %v", res, err)
	}
	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Category: "emergency_room"})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceMGH}) {
		t.Errorf("alternate category: %+v %v", res, err)
	}
	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Category: "health_care"})
	if err != nil || res.Total != 3 {
		t.Errorf("hierarchy category: %+v %v", res, err)
	}
	box := [4]float64{-71.07, 42.36, -71.06, 42.37}
	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Q: "hospital", BBox: &box})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceMGH}) {
		t.Errorf("bbox: %+v %v", res, err)
	}

	_, err = ix.SearchPlaces(ctx, search.PlaceQuery{})
	invalidParam(t, err, "q")
	_, err = ix.SearchPlaces(ctx, search.PlaceQuery{Group: "spaceport"})
	invalidParam(t, err, "group")
}

func TestNearest(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	res, err := ix.Nearest(ctx, search.NearestQuery{Lat: fx.MGH[1], Lon: fx.MGH[0], Group: "hospital"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.InCoverage || res.RadiusM != 25000 || res.Group != "hospital" || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceMGH, fx.PlaceTufts}) {
		t.Errorf("hospitals: %+v", res)
	}
	if *res.Results[0].DistanceM != 0 || *res.Results[1].DistanceM < 1000 {
		t.Errorf("distances %v %v", *res.Results[0].DistanceM, *res.Results[1].DistanceM)
	}
	res, err = ix.Nearest(ctx, search.NearestQuery{Lat: fx.MGH[1], Lon: fx.MGH[0], Group: "hospital", RadiusM: 500})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceMGH}) {
		t.Errorf("within 500 m: %+v %v", res, err)
	}
	res, err = ix.Nearest(ctx, search.NearestQuery{Lat: fx.MGH[1], Lon: fx.MGH[0], Group: "hospital", Limit: 1})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceMGH}) {
		t.Errorf("limit 1: %+v %v", res, err)
	}
	for group, want := range map[string]string{"fuel": fx.PlaceShell, "shelter": fx.PlaceInn, "pharmacy": fx.PlaceCVS,
		"fire_station": fx.PlaceFire, "grocery": fx.PlaceStar} {
		res, err = ix.Nearest(ctx, search.NearestQuery{Lat: fx.CVS[1], Lon: fx.CVS[0], Group: group})
		if err != nil || !slices.Equal(placeIDs(res.Results), []string{want}) {
			t.Errorf("%s: %+v %v", group, res, err)
		}
	}
	res, err = ix.Nearest(ctx, search.NearestQuery{Lat: 40.7, Lon: -74, Group: "hospital"})
	if err != nil || res.InCoverage || len(res.Results) != 0 || res.Results == nil {
		t.Errorf("outside: %+v %v", res, err)
	}
	_, err = ix.Nearest(ctx, search.NearestQuery{Lat: 42.36, Lon: -71.06})
	invalidParam(t, err, "group")
}

func TestPlace(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	p, err := ix.Place(ctx, fx.PlaceMGH)
	if err != nil {
		t.Fatal(err)
	}
	if p.Names.Primary != "Massachusetts General Hospital" || p.Names.Common["es"] != "Hospital General de Massachusetts" ||
		*p.Categories.Primary != "general_hospital" || !slices.Equal(p.Categories.Alternate, []string{"emergency_room"}) ||
		p.Address == nil || *p.Address.Freeform != "55 Fruit St" || *p.Address.Locality != "Boston" || *p.Address.Country != "US" ||
		p.Address.Street != nil || !slices.Equal(p.Phones, []string{"+16177262000"}) ||
		!slices.Equal(p.Websites, []string{"https://www.massgeneral.org/"}) || p.Brand != nil ||
		len(p.Sources) != 1 || p.Sources[0].Dataset != "meta" || p.Release != "2026-11-18.0" || !strings.Contains(p.MapURL, fx.PlaceMGH) {
		t.Errorf("MGH = %+v", p)
	}
	p, err = ix.Place(ctx, fx.PlaceCVS)
	if err != nil || p.Brand == nil || *p.Brand.Name != "CVS Pharmacy" || *p.Brand.Wikidata != "Q2078880" {
		t.Errorf("CVS = %+v %v", p, err)
	}
	p, err = ix.Place(ctx, fx.PlaceShell)
	if err != nil || p.Address != nil || p.Phones == nil || p.Websites == nil || p.Categories.Alternate == nil {
		t.Errorf("Shell = %+v %v", p, err)
	}
	if _, err := ix.Place(ctx, fx.PlaceClosed); !errors.Is(err, search.ErrNotFound) {
		t.Errorf("closed place: %v", err)
	}
}

func TestCategories(t *testing.T) {
	ix := open(t, fx.Region, nil)
	res, err := ix.Categories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != len(search.Groups) {
		t.Errorf("groups %+v", res.Groups)
	}
	counts := map[string]int{}
	for _, g := range res.Groups {
		counts[g.ID] = g.Count
	}
	want := map[string]int{"hospital": 2, "pharmacy": 1, "fire_station": 1, "grocery": 1, "fuel": 1, "shelter": 1, "police": 0}
	for g, n := range want {
		if counts[g] != n {
			t.Errorf("group %s = %d, want %d", g, counts[g], n)
		}
	}
	cats := map[string]search.CategoryCount{}
	for i, c := range res.Categories {
		cats[c.ID] = c
		if i > 0 && c.Count > res.Categories[i-1].Count {
			t.Errorf("categories not sorted by count: %+v", res.Categories)
		}
	}
	if c := cats["general_hospital"]; c.Count != 2 || c.Title != "General hospital" || c.Group == nil || *c.Group != "hospital" {
		t.Errorf("general_hospital = %+v", c)
	}
	if c := cats["cafe"]; c.Count != 1 || c.Group != nil {
		t.Errorf("cafe = %+v", c)
	}
}

func TestSearchAddresses(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	ids := func(q search.AddressQuery) []string {
		t.Helper()
		res, err := ix.SearchAddresses(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range res.Results {
			out = append(out, a.ID)
		}
		return out
	}
	res, err := ix.SearchAddresses(ctx, search.AddressQuery{Q: "55 fruit"})
	if err != nil || len(res.Results) != 1 {
		t.Fatalf("55 fruit: %+v %v", res, err)
	}
	a := res.Results[0]
	if a.ID != fx.AddressFruit || *a.Number != "55" || *a.Street != "Fruit Street" || *a.Postcode != "02114" ||
		*a.Locality != "Boston" || *a.Region != "MA" || *a.Country != "US" || a.Unit != nil || a.Freeform != nil ||
		a.Label != "55 Fruit Street, Boston, MA 02114" || a.DistanceM != nil {
		t.Errorf("55 Fruit St = %+v", a)
	}
	if got := ids(search.AddressQuery{Q: "1 beacon"}); !slices.Equal(got, []string{fx.AddressBeacon1}) {
		t.Errorf("1 beacon = %v", got)
	}
	if got := ids(search.AddressQuery{Q: "beacon street"}); len(got) != 2 {
		t.Errorf("beacon street = %v", got)
	}
	res, err = ix.SearchAddresses(ctx, search.AddressQuery{Q: "beacon", Near: &search.Point{Lat: 42.3578, Lon: -71.0620}})
	if err != nil || len(res.Results) != 2 {
		t.Fatalf("beacon near 24: %+v %v", res, err)
	}
	for _, a := range res.Results {
		if a.DistanceM == nil || (a.ID == fx.AddressBeacon24) != (*a.DistanceM == 0) {
			t.Errorf("distance of %s = %v", a.ID, a.DistanceM)
		}
	}
	for _, q := range []string{"100 obrien highway", "o'brien hwy cambridge", "monsignor 02141"} {
		if got := ids(search.AddressQuery{Q: q}); !slices.Equal(got, []string{fx.AddressOBrien}) {
			t.Errorf("%q = %v", q, got)
		}
	}
	if got := ids(search.AddressQuery{Q: "massachusetts ave"}); len(got) != 0 {
		t.Errorf("outside address found: %v", got)
	}
	_, err = ix.SearchAddresses(ctx, search.AddressQuery{Q: "  "})
	invalidParam(t, err, "q")

	places := open(t, fx.Region, func(o *builder.Options) { o.Types = []string{"places/place", "divisions/division"} })
	if places.HasAddresses() {
		t.Error("index without addresses has addresses")
	}
	if _, err := places.SearchAddresses(ctx, search.AddressQuery{Q: "beacon"}); !errors.Is(err, search.ErrNoAddresses) {
		t.Errorf("no addresses: %v", err)
	}
}

func divisionIDs(ds []search.Division) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.ID
	}
	return out
}

func TestReverse(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	res, err := ix.Reverse(ctx, fx.Beacon1[1], fx.Beacon1[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.InCoverage || res.Address == nil || res.Address.ID != fx.AddressBeacon1 || *res.Address.DistanceM != 0 {
		t.Errorf("reverse at 1 Beacon St: %+v", res)
	}
	if got := divisionIDs(res.Divisions); !slices.Equal(got, []string{fx.DivisionBeaconHill, fx.DivisionBoston, fx.DivisionMA, fx.DivisionUS}) {
		t.Errorf("divisions = %v", got)
	}
	bh := res.Divisions[0]
	if bh.Name != "Beacon Hill" || bh.Subtype != "neighborhood" || bh.Country != "US" || *bh.Region != "US-MA" ||
		len(bh.Parents) != 3 || bh.Parents[0].ID != fx.DivisionBoston || bh.Parents[2].ID != fx.DivisionUS || bh.DistanceM != nil {
		t.Errorf("Beacon Hill = %+v", bh)
	}

	// Harbour water inside the region: Boston's land area, no address within the radius.
	res, err = ix.Reverse(ctx, 42.35, -71.03, 200)
	if err != nil || res.Address != nil || !slices.Equal(divisionIDs(res.Divisions), []string{fx.DivisionBoston, fx.DivisionMA, fx.DivisionUS}) {
		t.Errorf("harbour: %+v %v", res, err)
	}
	res, err = ix.Reverse(ctx, 42.37, -71.09, 2000)
	if err != nil || res.Address == nil || res.Address.ID != fx.AddressOBrien ||
		!slices.Equal(divisionIDs(res.Divisions), []string{fx.DivisionCambridge, fx.DivisionMA, fx.DivisionUS}) {
		t.Errorf("Cambridge: %+v %v", res, err)
	}
	// Division areas are clipped to the region.
	res, err = ix.Reverse(ctx, 42.35, -70.95, 200)
	if err != nil || res.InCoverage || len(res.Divisions) != 0 || res.Divisions == nil {
		t.Errorf("outside the region: %+v %v", res, err)
	}
}

func TestSearchDivisions(t *testing.T) {
	ix := open(t, fx.Region, nil)
	ctx := context.Background()
	res, err := ix.SearchDivisions(ctx, search.DivisionQuery{Q: "boston"})
	if err != nil || len(res.Results) == 0 {
		t.Fatalf("boston: %+v %v", res, err)
	}
	b := res.Results[0]
	if b.ID != fx.DivisionBoston || b.Subtype != "locality" || b.Location != (search.Location{Lat: 42.3601, Lon: -71.0589}) ||
		b.BBox[0] > -71.07 || len(b.Parents) != 2 || b.Parents[0].ID != fx.DivisionMA || b.Parents[0].Subtype != "region" {
		t.Errorf("Boston = %+v", b)
	}
	for q, want := range map[string]string{"波士顿": fx.DivisionBoston, "mass": fx.DivisionMA, "united": fx.DivisionUS, "charles": fx.DivisionCharlestown} {
		res, err := ix.SearchDivisions(ctx, search.DivisionQuery{Q: q})
		if err != nil || len(res.Results) == 0 || res.Results[0].ID != want {
			t.Errorf("%s: %+v %v", q, res, err)
		}
	}
	res, err = ix.SearchDivisions(ctx, search.DivisionQuery{Q: "b", Subtype: "neighborhood"})
	if err != nil || !slices.Equal(divisionIDs(res.Results), []string{fx.DivisionBeaconHill}) {
		t.Errorf("neighborhoods: %+v %v", res, err)
	}
	res, err = ix.SearchDivisions(ctx, search.DivisionQuery{Q: "c", Near: &search.Point{Lat: 42.378, Lon: -71.063}})
	if err != nil || len(res.Results) != 2 || res.Results[0].DistanceM == nil {
		t.Errorf("near: %+v %v", res, err)
	}
	if res, err := ix.SearchDivisions(ctx, search.DivisionQuery{Q: "worcester"}); err != nil || res.Total != 0 {
		t.Errorf("worcester: %+v %v", res, err)
	}
	_, err = ix.SearchDivisions(ctx, search.DivisionQuery{Q: "boston", Subtype: "galaxy"})
	invalidParam(t, err, "subtype")
}

func TestShardsAndSwap(t *testing.T) {
	ctx := context.Background()
	full, _ := fx.Build(t, t.TempDir(), fx.Region, nil)
	east, _ := fx.Build(t, t.TempDir(), fx.EastRegion, nil)
	ix := search.NewIndex(quiet)
	defer ix.CloseAll()
	if _, err := ix.SearchPlaces(ctx, search.PlaceQuery{Q: "x"}); !errors.Is(err, search.ErrNoIndex) {
		t.Errorf("empty index: %v", err)
	}
	if err := ix.Open("full", full); err != nil {
		t.Fatal(err)
	}
	if err := ix.Open("east", east); err != nil {
		t.Fatal(err)
	}
	if len(ix.Shards()) != 2 || !ix.Covers(fx.MGH[1], fx.MGH[0]) {
		t.Errorf("shards %+v", ix.Shards())
	}
	res, err := ix.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital"})
	if err != nil || res.Total != 2 || len(res.Results) != 2 {
		t.Errorf("merged hospitals: %+v %v", res, err)
	}
	near, err := ix.Nearest(ctx, search.NearestQuery{Lat: fx.CVS[1], Lon: fx.CVS[0], Group: "pharmacy"})
	if err != nil || len(near.Results) != 1 {
		t.Errorf("merged nearest: %+v %v", near, err)
	}
	rev, err := ix.Reverse(ctx, fx.Beacon1[1], fx.Beacon1[0], 0)
	if err != nil || len(rev.Divisions) != 4 {
		t.Errorf("merged reverse: %+v %v", rev, err)
	}

	if err := ix.Close("full"); err != nil {
		t.Fatal(err)
	}
	if ix.Covers(fx.MGH[1], fx.MGH[0]) || !ix.Covers(fx.CVS[1], fx.CVS[0]) {
		t.Error("east coverage")
	}
	res, err = ix.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital"})
	if err != nil || !slices.Equal(placeIDs(res.Results), []string{fx.PlaceTufts}) {
		t.Errorf("east hospitals: %+v %v", res, err)
	}

	// Swapping while queries run never fails them.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := ix.SearchPlaces(ctx, search.PlaceQuery{Q: "hospital"}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	for i := range 10 {
		p := full
		if i%2 == 1 {
			p = east
		}
		if err := ix.Swap("east", p); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("query during swap: %v", err)
	}
	if err := ix.Open("bad", filepath.Join(t.TempDir(), "missing.sqlite")); err == nil {
		t.Error("missing file opened")
	}
	if err := ix.Ping(ctx, "east"); err != nil {
		t.Error(err)
	}
	if err := ix.Ping(ctx, "bad"); !errors.Is(err, search.ErrNoIndex) {
		t.Errorf("ping unknown key: %v", err)
	}
}

func TestService(t *testing.T) {
	ctx := context.Background()
	path, _ := fx.Build(t, t.TempDir(), fx.Region, nil)
	ix := search.NewIndex(quiet)
	defer ix.CloseAll()
	svc := search.NewService(ix)
	var _ core.Service = svc
	if svc.ID() != "search" {
		t.Error(svc.ID())
	}
	sv := core.Served{Entry: &model.StockEntry{ID: "stk_1"}, Dir: filepath.Dir(path), Files: []string{"search.sqlite"}}
	if err := svc.Activate(ctx, sv); err != nil {
		t.Fatal(err)
	}
	if err := svc.Health(ctx, sv); err != nil || !ix.Available() {
		t.Errorf("health: %v", err)
	}
	if err := svc.Deactivate(ctx, sv); err != nil {
		t.Fatal(err)
	}
	if err := svc.Health(ctx, sv); err == nil || ix.Available() {
		t.Error("healthy after deactivate")
	}
	if err := svc.Activate(ctx, core.Served{Entry: &model.StockEntry{ID: "stk_2"}, Dir: t.TempDir()}); err == nil {
		t.Error("activated a folder without an index")
	}
	if err := svc.Activate(ctx, core.Served{Dir: filepath.Dir(path)}); err == nil {
		t.Error("activated without an entry")
	}
}

func TestVerifyFile(t *testing.T) {
	ctx := context.Background()
	path, _ := fx.Build(t, t.TempDir(), fx.Region, nil)
	counts, err := search.VerifyFile(ctx, path)
	if err != nil || counts["places"] != 8 {
		t.Fatalf("%v %v", counts, err)
	}
	if _, err := search.VerifyFile(ctx, filepath.Join(t.TempDir(), "nope.sqlite")); err == nil {
		t.Error("missing file verified")
	}
}
