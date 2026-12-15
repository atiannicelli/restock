// Package search serves the offline place, address and division search index (search.sqlite) built by
// internal/search/builder. Query results follow the portal contract's Places schemas exactly.
package search

import "errors"

// FileName is the index file inside a stocked version folder.
const FileName = "search.sqlite"

// SchemaVersion is the search.sqlite layout version recorded in its meta table.
const SchemaVersion = 1

var (
	// ErrNoIndex means no search index is open.
	ErrNoIndex = errors.New("no search index stocked")
	// ErrNoAddresses means the open indexes have no addresses.
	ErrNoAddresses = errors.New("no address index stocked")
	// ErrNotFound means no place has the requested id.
	ErrNotFound = errors.New("not found")
)

// Location is a WGS 84 point.
type Location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// PlaceSummary is the portal PlaceSummary schema.
type PlaceSummary struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Category      *string  `json:"category"`
	CategoryTitle *string  `json:"category_title"`
	Group         *string  `json:"group"`
	Location      Location `json:"location"`
	AddressLine   *string  `json:"address_line"`
	Confidence    float64  `json:"confidence"`
	DistanceM     *float64 `json:"distance_m"`
	BearingDeg    *float64 `json:"bearing_deg"`
}

// Names are a feature's primary name and names by language.
type Names struct {
	Primary string            `json:"primary"`
	Common  map[string]string `json:"common,omitempty"`
}

// Categories are a place's primary and alternate Overture categories.
type Categories struct {
	Primary   *string  `json:"primary"`
	Alternate []string `json:"alternate"`
}

// AddressParts is the portal AddressParts schema.
type AddressParts struct {
	Number   *string `json:"number"`
	Street   *string `json:"street"`
	Unit     *string `json:"unit"`
	Postcode *string `json:"postcode"`
	Locality *string `json:"locality"`
	Region   *string `json:"region"`
	Country  *string `json:"country"`
	Freeform *string `json:"freeform"`
}

// Brand is a place's brand.
type Brand struct {
	Name     *string `json:"name"`
	Wikidata *string `json:"wikidata"`
}

// Source is one dataset a place was built from.
type Source struct {
	Dataset  string  `json:"dataset"`
	RecordID *string `json:"record_id"`
}

// Place is the portal Place schema.
type Place struct {
	PlaceSummary
	Names      Names         `json:"names"`
	Categories Categories    `json:"categories"`
	Address    *AddressParts `json:"address"`
	Phones     []string      `json:"phones"`
	Websites   []string      `json:"websites"`
	Emails     []string      `json:"emails,omitempty"`
	Brand      *Brand        `json:"brand,omitempty"`
	Sources    []Source      `json:"sources"`
	Release    string        `json:"release"`
	MapURL     string        `json:"map_url"`
}

// PlaceResults is the portal PlaceResults schema.
type PlaceResults struct {
	Results    []PlaceSummary `json:"results"`
	Total      int            `json:"total"`
	Offset     int            `json:"offset"`
	NextOffset *int           `json:"next_offset"`
}

// NearestResults is the portal NearestResults schema.
type NearestResults struct {
	Group      string         `json:"group"`
	Origin     Location       `json:"origin"`
	RadiusM    int            `json:"radius_m"`
	InCoverage bool           `json:"in_coverage"`
	Results    []PlaceSummary `json:"results"`
}

// GroupCount is one emergency group in PlaceCategories.
type GroupCount struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Count int    `json:"count"`
}

// CategoryCount is one Overture category in PlaceCategories.
type CategoryCount struct {
	ID    string  `json:"id"`
	Title string  `json:"title"`
	Group *string `json:"group"`
	Count int     `json:"count"`
}

// PlaceCategories is the portal PlaceCategories schema.
type PlaceCategories struct {
	Groups     []GroupCount    `json:"groups"`
	Categories []CategoryCount `json:"categories"`
}

// Address is the portal Address schema.
type Address struct {
	AddressParts
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Location  Location `json:"location"`
	DistanceM *float64 `json:"distance_m"`
}

// AddressResults is the portal AddressResults schema.
type AddressResults struct {
	Results    []Address `json:"results"`
	Total      int       `json:"total"`
	Offset     int       `json:"offset"`
	NextOffset *int      `json:"next_offset"`
}

// DivisionRef is a containing division.
type DivisionRef struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtype string `json:"subtype"`
}

// Division is the portal Division schema.
type Division struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Subtype   string        `json:"subtype"`
	Country   string        `json:"country"`
	Region    *string       `json:"region"`
	Location  Location      `json:"location"`
	BBox      [4]float64    `json:"bbox"`
	Parents   []DivisionRef `json:"parents"`
	DistanceM *float64      `json:"distance_m"`
}

// DivisionResults is the portal DivisionResults schema.
type DivisionResults struct {
	Results    []Division `json:"results"`
	Total      int        `json:"total"`
	Offset     int        `json:"offset"`
	NextOffset *int       `json:"next_offset"`
}

// ReverseResult is the portal ReverseResult schema.
type ReverseResult struct {
	Location   Location   `json:"location"`
	InCoverage bool       `json:"in_coverage"`
	Address    *Address   `json:"address"`
	Divisions  []Division `json:"divisions"`
}

// Point is an optional query point.
type Point struct {
	Lat float64
	Lon float64
}

// PlaceQuery is a place search. At least one of Q, Category and Group is required.
type PlaceQuery struct {
	Q        string
	Near     *Point
	BBox     *[4]float64
	Category string
	Group    string
	Limit    int
	Offset   int
}

// NearestQuery finds the nearest places of an emergency group.
type NearestQuery struct {
	Lat, Lon float64
	Group    string
	RadiusM  int
	Limit    int
}

// AddressQuery is an address search.
type AddressQuery struct {
	Q      string
	Near   *Point
	BBox   *[4]float64
	Limit  int
	Offset int
}

// DivisionQuery is a division search.
type DivisionQuery struct {
	Q       string
	Subtype string
	Near    *Point
	Limit   int
	Offset  int
}
