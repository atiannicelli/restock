package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Groups are the portal EmergencyGroup enum, in display order.
var Groups = []string{
	"hospital", "urgent_care", "pharmacy", "doctor", "shelter", "police", "fire_station", "water", "food", "grocery",
	"fuel", "hardware", "lodging", "community_centre",
}

var groupTitles = map[string]string{
	"hospital":         "Hospitals",
	"urgent_care":      "Urgent care",
	"pharmacy":         "Pharmacies",
	"doctor":           "Doctors and clinics",
	"shelter":          "Shelters",
	"police":           "Police",
	"fire_station":     "Fire stations",
	"water":            "Drinking water",
	"food":             "Food",
	"grocery":          "Groceries",
	"fuel":             "Fuel",
	"hardware":         "Hardware",
	"lodging":          "Lodging",
	"community_centre": "Community centres",
}

// categoryGroups maps Overture categories (taxonomy ids and the older category names) to emergency groups. An empty
// group stops the lookup, so a more specific category can opt out of its parent's group.
var categoryGroups = map[string]string{
	"hospital":           "hospital",
	"general_hospital":   "hospital",
	"specialty_hospital": "hospital",
	"emergency_room":     "hospital",

	"emergency_department":              "hospital",
	"emergency_or_urgent_care_facility": "urgent_care",
	"urgent_care_clinic":                "urgent_care",
	"walk_in_clinic":                    "urgent_care",
	"ambulance_or_ems_service":          "",

	"pharmacy_and_drug_store": "pharmacy",
	"pharmacy":                "pharmacy",
	"drugstore":               "pharmacy",

	"primary_care_or_general_clinic": "doctor",
	"family_practice":                "doctor",
	"community_health_center":        "doctor",
	"public_health_clinic":           "doctor",
	"doctors_office":                 "doctor",
	"pediatric_clinic":               "doctor",
	"internal_medicine":              "doctor",
	"doctor":                         "doctor",
	"medical_center":                 "doctor",
	"family_practice_doctor":         "doctor",
	"general_practitioner":           "doctor",

	"homeless_shelter":  "shelter",
	"emergency_shelter": "shelter",

	"police_station":    "police",
	"police_department": "police",

	"fire_station":    "fire_station",
	"fire_department": "fire_station",

	"water_store":              "water",
	"drinking_water_dispenser": "water",
	"water_supplier":           "water",
	"water_delivery":           "water",
	"bottled_water_company":    "water",
	"drinking_water":           "water",

	"food_bank":            "food",
	"soup_kitchen":         "food",
	"restaurant":           "food",
	"casual_eatery":        "food",
	"fast_food_restaurant": "food",
	"food_court":           "food",
	"food_truck_stand":     "food",

	"grocery_store":        "grocery",
	"supermarket":          "grocery",
	"convenience_store":    "grocery",
	"warehouse_club_store": "grocery",
	"farmers_market":       "grocery",
	"public_market":        "grocery",

	"fueling_station":     "fuel",
	"gas_station":         "fuel",
	"ev_charging_station": "",

	"hardware_store":          "hardware",
	"home_improvement_store":  "hardware",
	"building_supply_store":   "hardware",
	"do_it_yourself_store":    "hardware",
	"electrical_supply_store": "hardware",

	"lodging":           "lodging",
	"hotel":             "lodging",
	"motel":             "lodging",
	"inn":               "lodging",
	"hostel":            "lodging",
	"bed_and_breakfast": "lodging",
	"campground":        "lodging",

	"community_center": "community_centre",
	"civic_center":     "community_centre",
}

// GroupFor returns the emergency group of a place from its primary category, its taxonomy hierarchy (root first) and
// its basic category, or "" when it has none. The most specific mapped category wins.
func GroupFor(primary string, hierarchy []string, basic string) string {
	try := make([]string, 0, len(hierarchy)+2)
	try = append(try, primary)
	for i := len(hierarchy) - 1; i >= 0; i-- {
		try = append(try, hierarchy[i])
	}
	try = append(try, basic)
	for _, c := range try {
		if c == "" {
			continue
		}
		if g, ok := categoryGroups[c]; ok {
			return g
		}
	}
	return ""
}

// GroupTitle is the display title of an emergency group.
func GroupTitle(g string) string { return groupTitles[g] }

// ValidGroup reports whether g is an EmergencyGroup.
func ValidGroup(g string) bool { _, ok := groupTitles[g]; return ok }

// CategoryTitle turns a category id into words: "general_hospital" becomes "General hospital".
func CategoryTitle(id string) string {
	s := strings.TrimSpace(strings.ReplaceAll(id, "_", " "))
	if s == "" {
		return id
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// DivisionSubtypes are the portal DivisionSubtype enum, largest first.
var DivisionSubtypes = []string{
	"country", "dependency", "macroregion", "region", "macrocounty", "county", "localadmin", "locality", "borough",
	"macrohood", "neighborhood", "microhood",
}

var subtypeRank = func() map[string]int {
	m := map[string]int{}
	for i, s := range DivisionSubtypes {
		m[s] = i
	}
	return m
}()

// ValidSubtype reports whether s is a DivisionSubtype.
func ValidSubtype(s string) bool { _, ok := subtypeRank[s]; return ok }

// SubtypeRank orders division subtypes from largest (0) to smallest.
func SubtypeRank(s string) int {
	if r, ok := subtypeRank[s]; ok {
		return r
	}
	return len(DivisionSubtypes)
}
