package ollama

import (
	"context"
	"os"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
)

func TestOnlineQwen3Manifest(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to run")
	}
	env := adaptertest.Env(t, nil)
	req := adaptertest.Request(t, Name, map[string]any{"model": "qwen3", "tag": "0.6b"}, nil)
	ctx := context.Background()
	v, err := (Adapter{}).Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	sz, err := (ManifestResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes < 100<<20 {
		t.Fatalf("size %+v %v", sz, err)
	}
	t.Logf("qwen3:0.6b %s, %d bytes in %d blobs", v.ID, sz.DownloadBytes, len(sz.Files))
}
