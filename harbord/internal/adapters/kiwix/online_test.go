package kiwix

import (
	"context"
	"os"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
)

func TestOnlineDevdocs(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to run")
	}
	env := adaptertest.Env(t, nil)
	req := adaptertest.Request(t, Name, map[string]any{"books": []Book{{Name: "devdocs_en_go"}}}, nil)
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	f := v.Files[0]
	if f.Checksum == nil || f.Bytes <= 0 || f.Bytes > 50<<20 || len(f.Mirrors) == 0 {
		t.Fatalf("%+v", f)
	}
	t.Logf("%s: %s, %d bytes, %d mirrors", v.ID, f.Name, f.Bytes, len(f.Mirrors))
	sz, err := (LengthResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes != f.Bytes {
		t.Fatalf("size %+v %v", sz, err)
	}
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
}
