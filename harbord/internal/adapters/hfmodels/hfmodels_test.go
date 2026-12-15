package hfmodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
)

func TestCheckFetch(t *testing.T) {
	onnx := []byte("onnx model bytes")
	sum := sha256.Sum256(onnx)
	commit := strings.Repeat("ab", 20)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/immich-app/clip/revision/v2":
			fmt.Fprintf(w, `{"sha":%q}`, commit)
		case "/api/models/immich-app/clip/tree/" + commit:
			if r.URL.Query().Get("cursor") == "" {
				w.Header().Set("Link", `<`+srv.URL+r.URL.Path+`?recursive=true&cursor=2>; rel="next"`)
				fmt.Fprintf(w, `[{"type":"directory","path":"visual"},{"type":"file","path":"visual/model.onnx","size":134,"lfs":{"oid":%q,"size":%d}},{"type":"file","path":"visual/model.armnn","size":3}]`, hex.EncodeToString(sum[:]), len(onnx))
				return
			}
			w.Write([]byte(`[{"type":"file","path":"config.json","size":2}]`))
		case "/immich-app/clip/resolve/" + commit + "/visual/model.onnx":
			w.Write(onnx)
		case "/immich-app/clip/resolve/" + commit + "/config.json":
			w.Write([]byte("{}"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := adaptertest.Env(t, srv.Client())
	req := adaptertest.Request(t, Name, map[string]any{
		"endpoint": srv.URL, "revision": "v2",
		"models":           []any{map[string]any{"repo": "immich-app/clip", "dir": "clip/ViT"}},
		"exclude_suffixes": []string{".armnn"},
	}, nil)
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(v.ID, "v2-") || len(v.Files) != 2 {
		t.Fatalf("version %s with %+v", v.ID, v.Files)
	}
	size, err := TreeResolver{}.Resolve(ctx, env, req, v)
	if err != nil || size.DownloadBytes != int64(len(onnx))+2 {
		t.Fatalf("size %+v, %v", size, err)
	}
	v = adaptertest.Roundtrip(t, v)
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
	b, err := os.ReadFile(filepath.Join(staging, "out", "clip", "ViT", "v2", "visual", "model.onnx"))
	if err != nil || string(b) != string(onnx) {
		t.Fatalf("model %q, %v", b, err)
	}
}

func TestDecodeRejects(t *testing.T) {
	for _, cfg := range []map[string]any{
		{"revision": "v2"},
		{"revision": "v2", "models": []any{map[string]any{"repo": "bad", "dir": "x"}}},
		{"revision": "v2", "models": []any{map[string]any{"repo": "a/b", "dir": "../x"}}},
	} {
		if _, err := decode(adaptertest.Request(t, Name, cfg, nil)); err == nil {
			t.Errorf("%v: no error", cfg)
		}
	}
}
