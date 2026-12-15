package httpindex

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// The subset of RFC 9535 JSONPath the manifest uses: $, .name, ['name'], [n], [*], .*, ..name, ..[*], and filters
// [?@.path op literal] with op one of == != < <= > >=, [?@.path] existence tests, and && / || between them.

type selector struct {
	kind   byte // n name, i index, w wildcard, f filter
	name   string
	index  int
	filter *filterExpr
}

type segment struct {
	descendant bool
	sel        selector
}

type comparison struct {
	path    []segment
	op      string
	literal any // string, float64, bool, nil; absent op means an existence test
}

// filterExpr is a disjunction of conjunctions of comparisons.
type filterExpr struct {
	any [][]comparison
}

type jsonPath []segment

func parsePath(s string) (jsonPath, error) {
	p := &pathParser{s: strings.TrimSpace(s)}
	if !strings.HasPrefix(p.s, "$") {
		return nil, fmt.Errorf("JSONPath %q must start with $", s)
	}
	p.i = 1
	segs, err := p.segments(false)
	if err != nil {
		return nil, fmt.Errorf("JSONPath %q: %w", s, err)
	}
	if p.i != len(p.s) {
		return nil, fmt.Errorf("JSONPath %q: unexpected %q", s, p.s[p.i:])
	}
	return segs, nil
}

// parseField parses a relative field path such as "links[0]" or "meta.slug".
func parseField(s string) (jsonPath, error) {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "$"):
		return parsePath(s)
	case strings.HasPrefix(s, "["):
		return parsePath("$" + s)
	}
	return parsePath("$." + s)
}

type pathParser struct {
	s string
	i int
}

func (p *pathParser) peek(prefix string) bool { return strings.HasPrefix(p.s[p.i:], prefix) }

func (p *pathParser) skipSpace() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

// segments parses segments until the end of input or, in a filter, until an operator or closing bracket.
func (p *pathParser) segments(inFilter bool) ([]segment, error) {
	var out []segment
	for p.i < len(p.s) {
		switch {
		case p.peek(".."):
			p.i += 2
			if p.peek("[") {
				sels, err := p.bracket()
				if err != nil {
					return nil, err
				}
				for _, s := range sels {
					out = append(out, segment{descendant: true, sel: s})
				}
				continue
			}
			sel, err := p.dotName()
			if err != nil {
				return nil, err
			}
			out = append(out, segment{descendant: true, sel: sel})
		case p.peek("."):
			p.i++
			sel, err := p.dotName()
			if err != nil {
				return nil, err
			}
			out = append(out, segment{sel: sel})
		case p.peek("["):
			sels, err := p.bracket()
			if err != nil {
				return nil, err
			}
			if len(sels) != 1 {
				return nil, fmt.Errorf("selector lists are not supported")
			}
			out = append(out, segment{sel: sels[0]})
		default:
			if inFilter {
				return out, nil
			}
			return nil, fmt.Errorf("unexpected %q", p.s[p.i:])
		}
	}
	return out, nil
}

func (p *pathParser) dotName() (selector, error) {
	if p.peek("*") {
		p.i++
		return selector{kind: 'w'}, nil
	}
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '.' || c == '[' || c == ' ' || c == ']' || c == ')' || c == '=' || c == '!' || c == '<' || c == '>' || c == '&' || c == '|' {
			break
		}
		p.i++
	}
	if p.i == start {
		return selector{}, fmt.Errorf("empty name")
	}
	return selector{kind: 'n', name: p.s[start:p.i]}, nil
}

func (p *pathParser) bracket() ([]selector, error) {
	p.i++ // [
	p.skipSpace()
	var sel selector
	switch {
	case p.peek("*"):
		p.i++
		sel = selector{kind: 'w'}
	case p.peek("?"):
		p.i++
		f, err := p.filter()
		if err != nil {
			return nil, err
		}
		sel = selector{kind: 'f', filter: f}
	case p.peek("'") || p.peek(`"`):
		s, err := p.str()
		if err != nil {
			return nil, err
		}
		sel = selector{kind: 'n', name: s}
	default:
		start := p.i
		for p.i < len(p.s) && (p.s[p.i] == '-' || (p.s[p.i] >= '0' && p.s[p.i] <= '9')) {
			p.i++
		}
		n, err := strconv.Atoi(p.s[start:p.i])
		if err != nil {
			return nil, fmt.Errorf("bad selector at %q", p.s[start:])
		}
		sel = selector{kind: 'i', index: n}
	}
	p.skipSpace()
	if !p.peek("]") {
		return nil, fmt.Errorf("missing ] at %q", p.s[p.i:])
	}
	p.i++
	return []selector{sel}, nil
}

func (p *pathParser) str() (string, error) {
	q := p.s[p.i]
	p.i++
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '\\' && p.i+1 < len(p.s):
			b.WriteByte(p.s[p.i+1])
			p.i += 2
		case c == q:
			p.i++
			return b.String(), nil
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return "", fmt.Errorf("unterminated string")
}

func (p *pathParser) filter() (*filterExpr, error) {
	f := &filterExpr{}
	var and []comparison
	paren := false
	p.skipSpace()
	if p.peek("(") {
		paren = true
		p.i++
	}
	for {
		p.skipSpace()
		if !p.peek("@") {
			return nil, fmt.Errorf("filter must compare @ paths, at %q", p.s[p.i:])
		}
		p.i++
		path, err := p.segments(true)
		if err != nil {
			return nil, err
		}
		c := comparison{path: path}
		p.skipSpace()
		for _, op := range []string{"==", "!=", "<=", ">=", "<", ">"} {
			if p.peek(op) {
				p.i += len(op)
				c.op = op
				p.skipSpace()
				lit, err := p.literal()
				if err != nil {
					return nil, err
				}
				c.literal = lit
				break
			}
		}
		and = append(and, c)
		p.skipSpace()
		switch {
		case p.peek("&&"):
			p.i += 2
		case p.peek("||"):
			p.i += 2
			f.any = append(f.any, and)
			and = nil
		default:
			f.any = append(f.any, and)
			if paren {
				if !p.peek(")") {
					return nil, fmt.Errorf("missing ) in filter")
				}
				p.i++
			}
			return f, nil
		}
	}
}

func (p *pathParser) literal() (any, error) {
	switch {
	case p.peek("'") || p.peek(`"`):
		return p.str()
	case p.peek("true"):
		p.i += 4
		return true, nil
	case p.peek("false"):
		p.i += 5
		return false, nil
	case p.peek("null"):
		p.i += 4
		return nil, nil
	}
	start := p.i
	for p.i < len(p.s) && strings.ContainsRune("+-.0123456789eE", rune(p.s[p.i])) {
		p.i++
	}
	f, err := strconv.ParseFloat(p.s[start:p.i], 64)
	if err != nil {
		return nil, fmt.Errorf("bad literal at %q", p.s[start:])
	}
	return f, nil
}

// eval applies the path to a document decoded with UseNumber.
func (jp jsonPath) eval(root any) []any {
	nodes := []any{root}
	for _, seg := range jp {
		var next []any
		for _, n := range nodes {
			targets := []any{n}
			if seg.descendant {
				targets = descendants(n, nil)
			}
			for _, t := range targets {
				next = append(next, seg.sel.apply(t)...)
			}
		}
		nodes = next
	}
	return nodes
}

func descendants(n any, out []any) []any {
	out = append(out, n)
	switch v := n.(type) {
	case []any:
		for _, c := range v {
			out = descendants(c, out)
		}
	case map[string]any:
		for _, k := range sortedKeys(v) {
			out = descendants(v[k], out)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func children(n any) []any {
	switch v := n.(type) {
	case []any:
		return v
	case map[string]any:
		out := make([]any, 0, len(v))
		for _, k := range sortedKeys(v) {
			out = append(out, v[k])
		}
		return out
	}
	return nil
}

func (s selector) apply(n any) []any {
	switch s.kind {
	case 'n':
		if m, ok := n.(map[string]any); ok {
			if c, ok := m[s.name]; ok {
				return []any{c}
			}
		}
	case 'i':
		if a, ok := n.([]any); ok {
			i := s.index
			if i < 0 {
				i += len(a)
			}
			if i >= 0 && i < len(a) {
				return []any{a[i]}
			}
		}
	case 'w':
		return children(n)
	case 'f':
		var out []any
		for _, c := range children(n) {
			if s.filter.match(c) {
				out = append(out, c)
			}
		}
		return out
	}
	return nil
}

func (f *filterExpr) match(n any) bool {
	for _, and := range f.any {
		ok := true
		for _, c := range and {
			if !c.match(n) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func (c comparison) match(n any) bool {
	vals := jsonPath(c.path).eval(n)
	if c.op == "" {
		return len(vals) > 0
	}
	if len(vals) != 1 {
		return c.op == "!=" && len(vals) == 0
	}
	cmp, ok := compare(vals[0], c.literal)
	switch c.op {
	case "==":
		return ok && cmp == 0
	case "!=":
		return !ok || cmp != 0
	case "<":
		return ok && cmp < 0
	case "<=":
		return ok && cmp <= 0
	case ">":
		return ok && cmp > 0
	case ">=":
		return ok && cmp >= 0
	}
	return false
}

// compare orders a JSON value against a literal of the same type; ok is false for mismatched types.
func compare(v, lit any) (int, bool) {
	switch l := lit.(type) {
	case string:
		s, ok := v.(string)
		return strings.Compare(s, l), ok
	case float64:
		f, ok := number(v)
		if !ok {
			return 0, false
		}
		switch {
		case f < l:
			return -1, true
		case f > l:
			return 1, true
		}
		return 0, true
	case bool:
		b, ok := v.(bool)
		if !ok || b == l {
			return 0, ok
		}
		return 1, true
	case nil:
		return 0, v == nil
	}
	return 0, false
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	}
	return 0, false
}

// scalarString renders a scalar JSON value as text, for versions, keys and filters.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}
