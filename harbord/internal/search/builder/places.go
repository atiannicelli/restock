package builder

import (
	"encoding/json"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

var placeFields = []field{
	plain("id"), namesField("names"), plain("confidence"), plain("taxonomy"), plain("basic_category"),
	plain("categories"), plain("operating_status"), plain("addresses"), plain("phones"), plain("websites"),
	plain("emails"), plain("sources"),
	{key: "brand", col: "brand", expr: func(t string) string {
		if strings.Contains(strings.ToLower(t), "names") {
			return `{'wikidata': brand.wikidata, 'names': {'primary': brand.names."primary"}}`
		}
		return `{'wikidata': brand.wikidata}`
	}},
}

type names struct {
	Primary string            `json:"primary"`
	Common  map[string]string `json:"common,omitempty"`
}

type placeRec struct {
	ID         string   `json:"id"`
	Names      *names   `json:"names"`
	Confidence *float64 `json:"confidence"`
	Taxonomy   *struct {
		Primary    string   `json:"primary"`
		Hierarchy  []string `json:"hierarchy"`
		Alternates []string `json:"alternates"`
	} `json:"taxonomy"`
	BasicCategory string `json:"basic_category"`
	Categories    *struct {
		Primary   string   `json:"primary"`
		Alternate []string `json:"alternate"`
	} `json:"categories"`
	OperatingStatus string `json:"operating_status"`
	Addresses       []struct {
		Freeform string `json:"freeform"`
		Locality string `json:"locality"`
		Postcode string `json:"postcode"`
		Region   string `json:"region"`
		Country  string `json:"country"`
	} `json:"addresses"`
	Phones   []string `json:"phones"`
	Websites []string `json:"websites"`
	Emails   []string `json:"emails"`
	Brand    *struct {
		Wikidata string `json:"wikidata"`
		Names    *names `json:"names"`
	} `json:"brand"`
	Sources []struct {
		Dataset  string  `json:"dataset"`
		RecordID *string `json:"record_id"`
	} `json:"sources"`
}

// place is a row of the places table and its index entries.
type place struct {
	id, name, namesJSON          string
	category, grp                string
	alternates                   []string
	cats                         []string
	confidence                   float64
	postcode, locality, region   string
	country, freeform            string
	addressLine                  string
	phones, websites, emails     []string
	brandName, brandWikidata     string
	sourcesJSON                  string
	lon, lat                     float64
	ftsName, ftsCategory, ftsAdr string
}

type sourceOut struct {
	Dataset  string  `json:"dataset"`
	RecordID *string `json:"record_id"`
}

func decodePlace(j string, lon, lat float64) (*place, bool) {
	var r placeRec
	if json.Unmarshal([]byte(j), &r) != nil || r.ID == "" || r.Names == nil {
		return nil, false
	}
	name := strings.TrimSpace(r.Names.Primary)
	if name == "" || r.OperatingStatus == "permanently_closed" {
		return nil, false
	}
	p := &place{id: r.ID, name: name, lon: lon, lat: lat, confidence: 1}
	if r.Confidence != nil {
		p.confidence = *r.Confidence
	}
	nm := names{Primary: name, Common: r.Names.Common}
	p.namesJSON = mustJSON(nm)

	var hierarchy []string
	switch {
	case r.Taxonomy != nil && r.Taxonomy.Primary != "":
		p.category = r.Taxonomy.Primary
		p.alternates = r.Taxonomy.Alternates
		hierarchy = r.Taxonomy.Hierarchy
	case r.Categories != nil && r.Categories.Primary != "":
		p.category = r.Categories.Primary
		p.alternates = r.Categories.Alternate
	case r.BasicCategory != "":
		p.category = r.BasicCategory
	}
	p.alternates = dedupe(without(p.alternates, p.category))
	p.grp = search.GroupFor(p.category, hierarchy, r.BasicCategory)

	p.cats = dedupe(append(append(append([]string{p.category}, p.alternates...), hierarchy...), r.BasicCategory))
	var catWords []string
	for _, c := range dedupe(append(append([]string{p.category}, hierarchy...), r.BasicCategory)) {
		catWords = append(catWords, strings.ReplaceAll(c, "_", " "))
	}
	for _, c := range p.alternates {
		catWords = append(catWords, strings.ReplaceAll(c, "_", " "))
	}
	if p.grp != "" {
		catWords = append(catWords, search.GroupTitle(p.grp))
	}
	p.ftsCategory = strings.Join(catWords, " ")

	if len(r.Addresses) > 0 {
		a := r.Addresses[0]
		p.freeform, p.locality, p.postcode = clean(a.Freeform), clean(a.Locality), clean(a.Postcode)
		p.region, p.country = clean(a.Region), strings.ToUpper(clean(a.Country))
		p.addressLine = placeAddressLine(p.freeform, p.locality, p.region, p.postcode)
	}
	p.phones, p.websites, p.emails = nonEmpty(r.Phones), nonEmpty(r.Websites), nonEmpty(r.Emails)
	if r.Brand != nil {
		p.brandWikidata = clean(r.Brand.Wikidata)
		if r.Brand.Names != nil {
			p.brandName = clean(r.Brand.Names.Primary)
		}
	}
	src := make([]sourceOut, 0, len(r.Sources))
	seen := map[string]bool{}
	for _, s := range r.Sources {
		if s.Dataset == "" {
			continue
		}
		k := s.Dataset + "\x00"
		if s.RecordID != nil {
			k += *s.RecordID
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		src = append(src, sourceOut{Dataset: s.Dataset, RecordID: s.RecordID})
	}
	p.sourcesJSON = mustJSON(src)

	nameWords := []string{name}
	if d := deApostrophe(name); d != name {
		nameWords = append(nameWords, d)
	}
	for _, v := range r.Names.Common {
		if v != name {
			nameWords = append(nameWords, v)
		}
	}
	if p.brandName != "" && p.brandName != name {
		nameWords = append(nameWords, p.brandName)
	}
	p.ftsName = strings.Join(dedupe(nameWords), " ")
	p.ftsAdr = strings.Join(nonEmpty([]string{p.freeform, p.locality, p.postcode, p.region}), " ")
	return p, true
}

func placeAddressLine(freeform, locality, region, postcode string) string {
	parts := nonEmpty([]string{freeform})
	low := strings.ToLower(freeform)
	if locality != "" && !strings.Contains(low, strings.ToLower(locality)) {
		parts = append(parts, locality)
	}
	tail := strings.TrimSpace(region + " " + postcode)
	if tail != "" && !strings.Contains(low, strings.ToLower(tail)) {
		parts = append(parts, tail)
	}
	return strings.Join(parts, ", ")
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func clean(s string) string { return strings.TrimSpace(s) }

func nonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func without(in []string, s string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// deApostrophe joins words split by apostrophes ("McDonald's" becomes "McDonalds") so the tokenizer indexes the joined
// form too.
func deApostrophe(s string) string {
	return strings.NewReplacer("'", "", "’", "", "‘", "", "`", "").Replace(s)
}
