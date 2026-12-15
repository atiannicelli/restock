package github

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
)

func TestOnlineRipgrep(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to run")
	}
	env := adaptertest.Env(t, nil)
	req := adaptertest.Request(t, Name, map[string]any{
		"repo":     "BurntSushi/ripgrep",
		"assets":   []string{`^ripgrep-[0-9.]+-aarch64-apple-darwin\.tar\.gz$`},
		"checksum": map[string]any{"kind": "sidecar", "url_suffix": ".sha256"},
		"unpack":   "tar.gz",
	}, nil)
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	sz, err := (AssetResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes <= 0 || sz.DownloadBytes > 50<<20 {
		t.Fatalf("size %+v %v", sz, err)
	}
	t.Logf("%s: %s, %d bytes, checksum %v", v.ID, v.Files[0].Name, sz.DownloadBytes, v.Files[0].Checksum)
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(staging, "out", "*", "rg")); len(m) != 1 {
		t.Fatalf("rg not unpacked: %v", m)
	}
}
