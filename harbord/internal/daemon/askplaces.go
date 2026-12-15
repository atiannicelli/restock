package daemon

import (
	"context"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ask"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

// askPlaces answers Ask's search_places tool from the offline search index.
type askPlaces struct{ ix *search.Index }

func (a askPlaces) Available(context.Context) bool { return a.ix.Available() }

func (a askPlaces) Search(ctx context.Context, q ask.PlaceQuery) ([]ask.Place, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 5
	}
	var pt *search.Point
	if q.NearPoint != nil {
		pt = &search.Point{Lat: q.NearPoint.Lat, Lon: q.NearPoint.Lon}
	} else if strings.TrimSpace(q.Near) != "" {
		pt = a.locate(ctx, q.Near)
	}

	var sums []search.PlaceSummary
	if strings.TrimSpace(q.Query) == "" && q.Group != "" && pt != nil {
		res, err := a.ix.Nearest(ctx, search.NearestQuery{Lat: pt.Lat, Lon: pt.Lon, Group: q.Group,
			RadiusM: int(q.RadiusM), Limit: limit})
		if err != nil {
			return nil, err
		}
		sums = res.Results
	} else if strings.TrimSpace(q.Query) != "" || q.Group != "" {
		res, err := a.ix.SearchPlaces(ctx, search.PlaceQuery{Q: q.Query, Near: pt, Group: q.Group, Limit: limit})
		if err != nil {
			return nil, err
		}
		sums = res.Results
	}

	out := make([]ask.Place, 0, len(sums))
	for _, s := range sums {
		if q.RadiusM > 0 && s.DistanceM != nil && *s.DistanceM > q.RadiusM {
			continue
		}
		p := ask.Place{ID: s.ID, Kind: "place", Name: s.Name, Location: ask.Location{Lat: s.Location.Lat, Lon: s.Location.Lon},
			DistanceM: s.DistanceM}
		switch {
		case s.CategoryTitle != nil:
			p.Category = *s.CategoryTitle
		case s.Category != nil:
			p.Category = *s.Category
		}
		if s.AddressLine != nil {
			p.Address = *s.AddressLine
		}
		if full, err := a.ix.Place(ctx, s.ID); err == nil && full != nil && len(full.Phones) > 0 {
			p.Phone = full.Phones[0]
		}
		out = append(out, p)
	}

	if len(out) < limit && q.Group == "" && strings.TrimSpace(q.Query) != "" && a.ix.HasAddresses() {
		res, err := a.ix.SearchAddresses(ctx, search.AddressQuery{Q: q.Query, Near: pt, Limit: limit - len(out)})
		if err == nil {
			for _, ad := range res.Results {
				out = append(out, ask.Place{ID: ad.ID, Kind: "address", Name: ad.Label, Address: ad.Label,
					Location: ask.Location{Lat: ad.Location.Lat, Lon: ad.Location.Lon}, DistanceM: ad.DistanceM})
			}
		}
	}
	return out, nil
}

// locate turns a place name or an address into a point: a division (town, neighbourhood) first, then an address,
// then a place.
func (a askPlaces) locate(ctx context.Context, near string) *search.Point {
	if res, err := a.ix.SearchDivisions(ctx, search.DivisionQuery{Q: near, Limit: 1}); err == nil && len(res.Results) > 0 {
		l := res.Results[0].Location
		return &search.Point{Lat: l.Lat, Lon: l.Lon}
	}
	if a.ix.HasAddresses() {
		if res, err := a.ix.SearchAddresses(ctx, search.AddressQuery{Q: near, Limit: 1}); err == nil && len(res.Results) > 0 {
			l := res.Results[0].Location
			return &search.Point{Lat: l.Lat, Lon: l.Lon}
		}
	}
	if res, err := a.ix.SearchPlaces(ctx, search.PlaceQuery{Q: near, Limit: 1}); err == nil && len(res.Results) > 0 {
		l := res.Results[0].Location
		return &search.Point{Lat: l.Lat, Lon: l.Lon}
	}
	return nil
}
