package search

// DDL creates the tables of an empty search.sqlite. The FTS5 tables are contentless: they hold only the index and
// return rowids of the matching places, addresses and divisions.
const DDL = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;

CREATE TABLE places (
	rowid INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	names TEXT NOT NULL,
	category TEXT,
	alternates TEXT NOT NULL,
	grp TEXT,
	confidence REAL NOT NULL,
	number TEXT, street TEXT, unit TEXT, postcode TEXT, locality TEXT, region TEXT, country TEXT, freeform TEXT,
	address_line TEXT,
	phones TEXT NOT NULL,
	websites TEXT NOT NULL,
	emails TEXT NOT NULL,
	brand_name TEXT,
	brand_wikidata TEXT,
	sources TEXT NOT NULL,
	lon REAL NOT NULL,
	lat REAL NOT NULL
);
CREATE TABLE place_categories (cat TEXT NOT NULL, place INTEGER NOT NULL, PRIMARY KEY (cat, place)) WITHOUT ROWID;
CREATE TABLE categories (id TEXT PRIMARY KEY, grp TEXT, count INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE groups (id TEXT PRIMARY KEY, count INTEGER NOT NULL) WITHOUT ROWID;
CREATE VIRTUAL TABLE places_fts USING fts5(name, category, address, content='', tokenize='unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE places_rtree USING rtree(id, minx, maxx, miny, maxy, +grp TEXT);

CREATE TABLE addresses (
	rowid INTEGER PRIMARY KEY,
	id TEXT NOT NULL,
	number TEXT, street TEXT, unit TEXT, postcode TEXT, locality TEXT, region TEXT, country TEXT,
	label TEXT NOT NULL,
	lon REAL NOT NULL,
	lat REAL NOT NULL
);
CREATE VIRTUAL TABLE addresses_fts USING fts5(label, content='', tokenize='unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE addresses_rtree USING rtree(id, minx, maxx, miny, maxy);

CREATE TABLE divisions (
	rowid INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	names TEXT NOT NULL,
	subtype TEXT NOT NULL,
	country TEXT NOT NULL,
	region TEXT,
	population INTEGER,
	lon REAL NOT NULL,
	lat REAL NOT NULL,
	bbox TEXT NOT NULL,
	parents TEXT NOT NULL,
	area BLOB
);
CREATE VIRTUAL TABLE divisions_fts USING fts5(name, names, content='', tokenize='unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE divisions_rtree USING rtree(id, minx, maxx, miny, maxy);
`

// Indexes are created after the bulk load.
const Indexes = `
CREATE INDEX places_grp ON places (grp) WHERE grp IS NOT NULL;
`

// Meta keys.
const (
	MetaSchemaVersion = "schema_version"
	MetaRelease       = "release"
	MetaRegion        = "region"
	MetaBuiltAt       = "built_at"
	MetaCounts        = "counts"
	MetaTypes         = "types"
	MetaMinConfidence = "min_confidence"
)

// Insert statements, in DDL column order.
const (
	InsertPlace = `INSERT INTO places (rowid, id, name, names, category, alternates, grp, confidence, number, street, unit,
		postcode, locality, region, country, freeform, address_line, phones, websites, emails, brand_name, brand_wikidata,
		sources, lon, lat) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	InsertPlaceCategory = `INSERT OR IGNORE INTO place_categories (cat, place) VALUES (?,?)`
	InsertPlaceFTS      = `INSERT INTO places_fts (rowid, name, category, address) VALUES (?,?,?,?)`
	InsertPlaceRTree    = `INSERT INTO places_rtree (id, minx, maxx, miny, maxy, grp) VALUES (?,?,?,?,?,?)`
	InsertAddress       = `INSERT INTO addresses (rowid, id, number, street, unit, postcode, locality, region, country,
		label, lon, lat) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`
	InsertAddressFTS   = `INSERT INTO addresses_fts (rowid, label) VALUES (?,?)`
	InsertAddressRTree = `INSERT INTO addresses_rtree (id, minx, maxx, miny, maxy) VALUES (?,?,?,?,?)`
	InsertDivision     = `INSERT INTO divisions (rowid, id, name, names, subtype, country, region, population, lon, lat,
		bbox, parents, area) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`
	InsertDivisionFTS   = `INSERT INTO divisions_fts (rowid, name, names) VALUES (?,?,?)`
	InsertDivisionRTree = `INSERT INTO divisions_rtree (id, minx, maxx, miny, maxy) VALUES (?,?,?,?,?)`
)

// RequiredTables must exist in a usable search.sqlite.
var RequiredTables = []string{
	"meta", "places", "place_categories", "categories", "groups", "places_fts", "places_rtree", "addresses",
	"addresses_fts", "addresses_rtree", "divisions", "divisions_fts", "divisions_rtree",
}
