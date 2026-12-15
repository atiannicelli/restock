package apitest

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestContractsCompile(t *testing.T) {
	for _, c := range []*Contract{Admin(t), Portal(t)} {
		n := 0
		for tmpl, methods := range c.Templates() {
			for _, m := range methods {
				n++
				if got, _ := c.Operation(m, tmpl); got == "" {
					t.Errorf("%s %s not matched", m, tmpl)
				}
			}
		}
		if n < 20 {
			t.Fatalf("only %d operations", n)
		}
	}
	if got, _ := Portal(t).Template("/maps/styles/light.json"); got != "/maps/styles/{style_id}.json" {
		t.Errorf("style path matched %q", got)
	}
	a := Admin(t)
	if err := a.ValidateSchema("Problem", []byte(`{"type":"urn:snug-harbor:problem:x","title":"X","status":404,"code":"not_found"}`)); err != nil {
		t.Fatal(err)
	}
	if err := a.ValidateSchema("Problem", []byte(`{"title":"X"}`)); err == nil {
		t.Fatal("invalid problem accepted")
	}
	if err := a.Validate("GET", "/alerts", 200, "application/json", []byte(`{"alerts":[],"next_cursor":null}`)); err != nil {
		t.Fatal(err)
	}
	if err := a.Validate("GET", "/alerts", 200, "application/json", []byte(`{"alerts":[{"id":1}],"next_cursor":null}`)); err == nil {
		t.Fatal("invalid alert list accepted")
	}
}

func TestExternalCatalogRef(t *testing.T) {
	a := Admin(t)
	if err := a.ValidateSchema("CatalogItemDetail", []byte(`{"item":{"id":"x"},"custom":false,"status":{"available":true,"unavailable_reason":null,"stock_ids":[],"retired":false}}`)); err == nil {
		t.Fatal("invalid catalog item accepted")
	}
	b, err := os.ReadFile(filepath.Join(RepoRoot(t), "catalog", "items", "overture-search.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var item any
	if err := yaml.Unmarshal(b, &item); err != nil {
		t.Fatal(err)
	}
	detail := map[string]any{"item": item, "custom": false, "status": map[string]any{"available": true, "unavailable_reason": nil, "stock_ids": []string{}, "retired": false}}
	if err := a.ValidateValue("CatalogItemDetail", detail); err != nil {
		t.Fatal(err)
	}
}
