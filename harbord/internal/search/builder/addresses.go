package builder

import (
	"encoding/json"
	"strings"
)

var addressFields = []field{
	plain("id"), plain("number"), plain("street"), plain("unit"), plain("postcode"), plain("postal_city"),
	plain("address_levels"), plain("country"),
}

type addressRec struct {
	ID         string `json:"id"`
	Number     string `json:"number"`
	Street     string `json:"street"`
	Unit       string `json:"unit"`
	Postcode   string `json:"postcode"`
	PostalCity string `json:"postal_city"`
	Levels     []struct {
		Value string `json:"value"`
	} `json:"address_levels"`
	Country string `json:"country"`
}

type address struct {
	id, number, street, unit, postcode, locality, region, country string
	label, fts                                                    string
	lon, lat                                                      float64
}

// numberAfterStreet lists countries that write the house number after the street name.
var numberAfterStreet = map[string]bool{}

func init() {
	for _, c := range strings.Fields(`AR AT BA BE BG BO BR CH CL CO CR CZ DE DK EE ES FI GR HR HU IS IT LT LU LV MX NL NO
		PE PL PT RO RS SE SI SK TR UY VE`) {
		numberAfterStreet[c] = true
	}
}

// localityFirst lists countries whose second address line is "locality, region postcode".
var localityFirst = map[string]bool{"US": true, "CA": true, "AU": true, "PR": true, "GU": true, "VI": true, "AS": true, "MP": true}

func decodeAddress(j string, lon, lat float64) (*address, bool) {
	var r addressRec
	if json.Unmarshal([]byte(j), &r) != nil || r.ID == "" {
		return nil, false
	}
	a := &address{id: r.ID, number: clean(r.Number), street: clean(r.Street), unit: clean(r.Unit),
		postcode: clean(r.Postcode), country: strings.ToUpper(clean(r.Country)), lon: lon, lat: lat}
	var levels []string
	for _, l := range r.Levels {
		if v := clean(l.Value); v != "" {
			levels = append(levels, v)
		}
	}
	if len(levels) >= 2 {
		a.region = levels[0]
	}
	a.locality = clean(r.PostalCity)
	if a.locality == "" && len(levels) > 0 {
		a.locality = levels[len(levels)-1]
	}
	if a.street == "" && a.number == "" {
		return nil, false
	}
	a.label = addressLabel(a)
	words := []string{a.label}
	if d := deApostrophe(a.label); d != a.label {
		words = append(words, d)
	}
	words = append(words, streetVariants(a.street)...)
	words = append(words, levels...)
	a.fts = strings.Join(dedupe(words), " ")
	return a, true
}

func addressLabel(a *address) string {
	line1 := strings.TrimSpace(a.number + " " + a.street)
	if numberAfterStreet[a.country] {
		line1 = strings.TrimSpace(a.street + " " + a.number)
	}
	if a.unit != "" {
		line1 += " " + a.unit
	}
	var line2 string
	switch {
	case localityFirst[a.country]:
		line2 = a.locality
		if t := strings.TrimSpace(a.region + " " + a.postcode); t != "" {
			if line2 != "" {
				line2 += ", "
			}
			line2 += t
		}
	case a.country == "GB" || a.country == "IE":
		line2 = strings.Join(nonEmpty([]string{a.locality, a.postcode}), " ")
	default:
		line2 = strings.TrimSpace(a.postcode + " " + a.locality)
	}
	return strings.Join(nonEmpty([]string{line1, line2}), ", ")
}

var streetAbbrev = map[string][]string{
	"st": {"street", "saint"}, "ave": {"avenue"}, "av": {"avenue"}, "rd": {"road"}, "dr": {"drive"}, "ln": {"lane"},
	"blvd": {"boulevard"}, "ct": {"court"}, "pl": {"place"}, "sq": {"square"}, "hwy": {"highway"}, "pkwy": {"parkway"},
	"ter": {"terrace"}, "cir": {"circle"}, "cres": {"crescent"}, "trl": {"trail"}, "hts": {"heights"},
	"mt": {"mount"}, "ft": {"fort"}, "n": {"north"}, "s": {"south"}, "e": {"east"}, "w": {"west"},
	"ne": {"northeast"}, "nw": {"northwest"}, "se": {"southeast"}, "sw": {"southwest"}, "str": {"strasse", "straße"},
}

var streetFull = func() map[string]string {
	m := map[string]string{}
	for k, vs := range streetAbbrev {
		if len(k) > 1 {
			for _, v := range vs {
				if _, ok := m[v]; !ok || len(k) < len(m[v]) {
					m[v] = k
				}
			}
		}
	}
	return m
}()

// streetVariants returns the other spellings of a street's abbreviations, so "Main St" is also found as "Main
// Street" and "Ocean Boulevard" as "Ocean Blvd".
func streetVariants(street string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(street), func(r rune) bool { return r == ' ' || r == '.' || r == ',' }) {
		if vs, ok := streetAbbrev[w]; ok {
			out = append(out, vs...)
		}
		if a, ok := streetFull[w]; ok {
			out = append(out, a)
		}
		if strings.Contains(w, "ß") {
			out = append(out, strings.ReplaceAll(w, "ß", "ss"))
		}
	}
	return out
}
