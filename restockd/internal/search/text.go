package search

import (
	"strings"
	"unicode"
)

const maxTokens = 12

// Tokens splits text into lower-case words the way the FTS5 unicode61 tokenizer does.
func Tokens(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	return f
}

// ftsQuery builds an FTS5 MATCH expression: every token is a prefix match, except numbers before the last token
// (a house number must match exactly once the user has moved on to the street). op is AND or OR.
func ftsQuery(q, op string) string {
	toks := Tokens(q)
	if len(toks) > maxTokens {
		toks = toks[:maxTokens]
	}
	parts := make([]string, 0, len(toks))
	for i, t := range toks {
		p := `"` + t + `"`
		if i == len(toks)-1 || !isDigits(t) {
			p += "*"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " "+op+" ")
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// nameBoost rewards results whose name equals or starts with the query.
func nameBoost(name, q string) float64 {
	n, s := strings.Join(Tokens(name), " "), strings.Join(Tokens(q), " ")
	switch {
	case s == "":
		return 1
	case n == s:
		return 2
	case strings.HasPrefix(n, s):
		return 1.4
	}
	return 1
}
