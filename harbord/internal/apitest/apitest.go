// Package apitest validates HTTP responses against the OpenAPI contracts in api/ during tests.
package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// Contract is one OpenAPI document with a compiled-schema cache.
type Contract struct {
	url      string
	doc      map[string]any
	compiler *jsonschema.Compiler
	mu       sync.Mutex
	cache    map[string]*jsonschema.Schema
	routes   []route
}

// paramRE matches a quoted path parameter such as \{style_id\}, which may share a segment with a suffix like ".json".
var paramRE = regexp.MustCompile(`\\\{[^/}]+\\\}`)

type route struct {
	template string
	re       *regexp.Regexp
	literal  int
}

var (
	loadMu sync.Mutex
	loaded = map[string]*Contract{}
)

// Admin loads api/admin.openapi.yaml.
func Admin(t testing.TB) *Contract { return Load(t, "admin.openapi.yaml") }

// Portal loads api/portal.openapi.yaml.
func Portal(t testing.TB) *Contract { return Load(t, "portal.openapi.yaml") }

// RepoRoot walks up from the working directory to the directory that contains api/ and catalog/.
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, _ := os.Getwd()
	for {
		if fi, err := os.Stat(filepath.Join(dir, "api", "admin.openapi.yaml")); err == nil && !fi.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("apitest: repository root with api/ not found")
		}
		dir = parent
	}
}

// Load reads api/<name> from the repository root.
func Load(t testing.TB, name string) *Contract {
	t.Helper()
	loadMu.Lock()
	defer loadMu.Unlock()
	if c, ok := loaded[name]; ok {
		return c
	}
	b, err := os.ReadFile(filepath.Join(RepoRoot(t), "api", name))
	if err != nil {
		t.Fatal(err)
	}
	var y any
	if err := yaml.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(y)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
	if err != nil {
		t.Fatal(err)
	}
	c := &Contract{url: "file://" + filepath.ToSlash(filepath.Join(RepoRoot(t), "api", name)), doc: doc.(map[string]any), cache: map[string]*jsonschema.Schema{}}
	c.compiler = jsonschema.NewCompiler()
	c.compiler.DefaultDraft(jsonschema.Draft2020)
	c.compiler.UseLoader(jsonschema.SchemeURLLoader{"file": jsonschema.FileLoader{}})
	c.compiler.UseRegexpEngine(compileRegexp)
	if err := c.compiler.AddResource(c.url, doc); err != nil {
		t.Fatal(err)
	}
	paths, _ := c.doc["paths"].(map[string]any)
	for tmpl := range paths {
		parts := strings.Split(tmpl, "/")
		lit := 0
		for i, p := range parts {
			q := regexp.QuoteMeta(p)
			parts[i] = paramRE.ReplaceAllString(q, `[^/]+`)
			if parts[i] == q {
				lit++
			}
		}
		c.routes = append(c.routes, route{template: tmpl, re: regexp.MustCompile("^" + strings.Join(parts, "/") + "$"), literal: lit})
	}
	sort.Slice(c.routes, func(i, j int) bool { return c.routes[i].literal > c.routes[j].literal })
	loaded[name] = c
	return c
}

// Template returns the path template that matches a concrete path (without the server prefix), preferring the one
// with the most literal segments.
func (c *Contract) Template(path string) (string, bool) {
	for _, r := range c.routes {
		if r.re.MatchString(path) {
			return r.template, true
		}
	}
	return "", false
}

func escape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func (c *Contract) lookup(ptr []string) any {
	var cur any = c.doc
	for _, p := range ptr {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

func (c *Contract) deref(ptr []string) ([]string, map[string]any) {
	for i := 0; i < 10; i++ {
		m, _ := c.lookup(ptr).(map[string]any)
		if m == nil {
			return ptr, nil
		}
		ref, ok := m["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#/") {
			return ptr, m
		}
		ptr = strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		for k := range ptr {
			ptr[k] = strings.ReplaceAll(strings.ReplaceAll(ptr[k], "~1", "/"), "~0", "~")
		}
	}
	return ptr, nil
}

func (c *Contract) compile(ptr []string) (*jsonschema.Schema, error) {
	esc := make([]string, len(ptr))
	for i, p := range ptr {
		esc[i] = escape(p)
	}
	loc := c.url + "#/" + strings.Join(esc, "/")
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.cache[loc]; ok {
		return s, nil
	}
	s, err := c.compiler.Compile(loc)
	if err != nil {
		return nil, err
	}
	c.cache[loc] = s
	return s, nil
}

// Operation reports whether the contract defines method on path (a concrete path without the server prefix).
func (c *Contract) Operation(method, path string) (template string, op map[string]any) {
	tmpl, ok := c.Template(path)
	if !ok {
		return "", nil
	}
	_, op = c.deref([]string{"paths", tmpl, strings.ToLower(method)})
	return tmpl, op
}

// Validate checks a response body for method and path (without the server prefix) against the contract. It
// returns an error for undocumented paths, methods, status codes and content types, and for schema violations.
func (c *Contract) Validate(method, path string, status int, contentType string, body []byte) error {
	tmpl, op := c.Operation(method, path)
	if tmpl == "" {
		return fmt.Errorf("%s %s: path not in contract", method, path)
	}
	if op == nil {
		return fmt.Errorf("%s %s: method not in contract", method, tmpl)
	}
	base := []string{"paths", tmpl, strings.ToLower(method), "responses"}
	code := strconv.Itoa(status)
	var rptr []string
	var resp map[string]any
	for _, k := range []string{code, code[:1] + "XX", "default"} {
		if p, m := c.deref(append(append([]string{}, base...), k)); m != nil {
			rptr, resp = p, m
			break
		}
	}
	if resp == nil {
		if status >= 400 && strings.HasPrefix(contentType, "application/problem+json") {
			return c.ValidateSchema("Problem", body)
		}
		return fmt.Errorf("%s %s: status %d not in contract", method, tmpl, status)
	}
	content, _ := resp["content"].(map[string]any)
	if len(content) == 0 {
		if len(bytes.TrimSpace(body)) > 0 && status != http.StatusNoContent {
			return nil
		}
		return nil
	}
	mt := strings.TrimSpace(strings.Split(contentType, ";")[0])
	media, ok := content[mt].(map[string]any)
	if !ok {
		keys := make([]string, 0, len(content))
		for k := range content {
			keys = append(keys, k)
		}
		return fmt.Errorf("%s %s %d: content type %q not in contract %v", method, tmpl, status, mt, keys)
	}
	if _, ok := media["schema"]; !ok || !strings.Contains(mt, "json") {
		return nil
	}
	sch, err := c.compile(append(append([]string{}, rptr...), "content", mt, "schema"))
	if err != nil {
		return fmt.Errorf("%s %s %d: compile: %w", method, tmpl, status, err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s %d: body is not JSON: %w", method, tmpl, status, err)
	}
	if err := sch.Validate(v); err != nil {
		return fmt.Errorf("%s %s %d: %v\nbody: %s", method, tmpl, status, err, truncate(body))
	}
	return nil
}

// ValidateSchema checks body against components/schemas/<name>.
func (c *Contract) ValidateSchema(name string, body []byte) error {
	sch, err := c.compile([]string{"components", "schemas", name})
	if err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: body is not JSON: %w", name, err)
	}
	if err := sch.Validate(v); err != nil {
		return fmt.Errorf("%s: %v\nbody: %s", name, err, truncate(body))
	}
	return nil
}

// ValidateValue marshals v and checks it against components/schemas/<name>.
func (c *Contract) ValidateValue(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.ValidateSchema(name, b)
}

// Check validates resp (its body is read and replaced) and fails the test on a mismatch. prefix is the server
// prefix to strip from the request path ("/v1" for admin, "/api/v1" for the portal).
func (c *Contract) Check(t testing.TB, prefix string, resp *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	path := strings.TrimPrefix(resp.Request.URL.Path, prefix)
	if err := c.Validate(resp.Request.Method, path, resp.StatusCode, resp.Header.Get("Content-Type"), body); err != nil {
		t.Error(err)
	}
	return body
}

// Templates lists all path templates with their methods, for coverage checks.
func (c *Contract) Templates() map[string][]string {
	out := map[string][]string{}
	paths, _ := c.doc["paths"].(map[string]any)
	for tmpl, v := range paths {
		m, _ := v.(map[string]any)
		for method := range m {
			switch method {
			case "get", "put", "post", "patch", "delete", "head", "options":
				out[tmpl] = append(out[tmpl], strings.ToUpper(method))
			}
		}
		sort.Strings(out[tmpl])
	}
	return out
}

// Phase returns the operation's x-phase ("" for MVP operations).
func (c *Contract) Phase(method, template string) string {
	_, op := c.deref([]string{"paths", template, strings.ToLower(method)})
	if op == nil {
		return ""
	}
	if p, ok := op["x-phase"].(string); ok {
		return p
	}
	return ""
}

var lookaround = regexp.MustCompile(`\(\?[=!][^()]*\)`)

// compileRegexp accepts the ECMA-262 patterns the contracts use. Go's RE2 has no lookarounds, so they are dropped,
// which makes those patterns slightly more permissive in tests.
func compileRegexp(s string) (jsonschema.Regexp, error) {
	re, err := regexp.Compile(s)
	if err == nil {
		return re, nil
	}
	return regexp.Compile(lookaround.ReplaceAllString(s, ""))
}

func truncate(b []byte) string {
	if len(b) > 2000 {
		return string(b[:2000]) + "..."
	}
	return string(b)
}
