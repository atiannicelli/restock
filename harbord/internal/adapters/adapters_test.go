package adapters

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type offline struct{}

func (offline) RoundTrip(*http.Request) (*http.Response, error) { return nil, core.ErrOffline }

// TestSupplies checks every MVP supply has a registered adapter and resolver, and that each variant's
// config decodes: Check gets as far as its first request (refused as offline) or succeeds without one.
func TestSupplies(t *testing.T) {
	f, err := manifest.LoadDir("../../../catalog")
	if err != nil {
		t.Fatal(err)
	}
	reg := core.NewRegistry()
	Register(reg)
	env := &core.Env{HTTP: &http.Client{Transport: offline{}}}
	region := model.Params{"region": model.Region{ID: "us-ma", Name: "Massachusetts", BBox: [4]float64{-73.5, 41.2, -69.9, 42.9}}}
	checked := map[string]int{}
	for i := range f.Supplies {
		it := &f.Supplies[i]
		if it.Source.Adapter == "overture-geoparquet" {
			continue
		}
		a, err := reg.Adapter(it.Source.Adapter)
		if err != nil {
			if it.Phase == "mvp" {
				t.Errorf("%s: adapter %s not registered", it.ID, it.Source.Adapter)
			}
			continue
		}
		if _, ok := reg.Resolvers[it.Size.Resolver]; !ok && it.Size.Resolver != "" {
			t.Errorf("%s: resolver %s not registered", it.ID, it.Size.Resolver)
		}
		for _, v := range it.Variants {
			cfg, err := it.ResolvedSource(v.ID)
			if err != nil {
				t.Fatalf("%s/%s: %v", it.ID, v.ID, err)
			}
			req := core.Request{Item: it, Variant: v.ID, Config: cfg, Params: region}
			if _, err := a.Check(context.Background(), env, req); err != nil && !errors.Is(err, core.ErrOffline) {
				t.Errorf("%s/%s: %v", it.ID, v.ID, err)
			}
			checked[it.Source.Adapter]++
		}
	}
	t.Logf("variants checked: %v", checked)
	for _, name := range []string{"kiwix-opds", "http-file", "http-index", "github-release", "ollama-registry", "overture-pmtiles", "kolibri-channel"} {
		if checked[name] == 0 {
			t.Errorf("no supply uses %s", name)
		}
	}
}

func TestResolverFallsBackToItemCheck(t *testing.T) {
	reg := core.NewRegistry()
	Register(reg)
	for _, name := range []string{"kiwix-length", "pinned", "http-head", "http-range", "index-field", "github-asset",
		"ollama-manifest", "pmtiles-dry-run", "kolibri-studio"} {
		if _, ok := reg.Resolvers[name]; !ok {
			t.Errorf("resolver %s missing", name)
		}
	}
	env := &core.Env{HTTP: &http.Client{Transport: offline{}}}
	it := &manifest.Supply{ID: "x", Source: manifest.Source{Adapter: "no-such-adapter"}}
	_, err := reg.Resolvers["http-head"].Resolve(context.Background(), env, core.Request{Item: it, Config: []byte(`{}`)}, nil)
	if !errors.Is(err, core.ErrUnknownAdapter) {
		t.Fatalf("err = %v", err)
	}
}
