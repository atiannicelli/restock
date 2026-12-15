package overturetiles

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

func TestOnlineBaseTheme(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to run")
	}
	env := adaptertest.Env(t, nil)
	ctx := context.Background()
	city := model.Params{"region": model.Region{Name: "Boston", BBox: [4]float64{-71.19, 42.23, -70.99, 42.40}}}
	req := adaptertest.Request(t, Name, map[string]any{"themes": []string{"base"}, "extent": "region"}, city)
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	sz, err := (DryRunResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes <= 0 {
		t.Fatalf("size %+v %v", sz, err)
	}
	t.Logf("release %s: base for Boston is %d bytes", v.ID, sz.DownloadBytes)

	// Extract a few blocks above z6 (base low-zoom tiles alone are ~40 MB) and check the file matches the dry run.
	block := model.Params{"region": model.Region{Name: "Back Bay", BBox: [4]float64{-71.09, 42.345, -71.07, 42.355}}}
	req = adaptertest.Request(t, Name, map[string]any{"themes": []string{"base"}, "extent": "region", "min_zoom": 6}, block)
	sz, err = (DryRunResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes > 50<<20 {
		t.Fatalf("size %+v %v", sz, err)
	}
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(staging, "out", "base.pmtiles"))
	if err != nil || st.Size() != sz.DownloadBytes {
		t.Fatalf("file %v bytes, dry run %d: %v", st.Size(), sz.DownloadBytes, err)
	}
	t.Logf("Back Bay base extract: %d bytes", st.Size())
}
