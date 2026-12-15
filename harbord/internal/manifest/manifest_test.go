package manifest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aead.dev/minisign"
)

func repoManifest(t *testing.T) string {
	dir, _ := filepath.Abs("../../../catalog")
	if _, err := os.Stat(filepath.Join(dir, "supplies")); err != nil {
		t.Skip("repository manifest not found")
	}
	return dir
}

func TestLoadRepositoryManifest(t *testing.T) {
	f, err := LoadDir(repoManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	snap := NewSnapshot(f, nil, "bundled")
	it, ok := snap.Supply("overture-region")
	if !ok {
		t.Fatal("overture-region missing")
	}
	cfg, err := it.ResolvedSource("essential")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Themes []string `json:"themes"`
	}
	if err := json.Unmarshal(cfg, &c); err != nil || len(c.Themes) == 0 {
		t.Fatalf("%v %s", err, cfg)
	}
	for _, th := range c.Themes {
		if th == "buildings" {
			t.Fatalf("essential variant should drop buildings: %v", c.Themes)
		}
	}
	if len(snap.Loadouts()) == 0 {
		t.Fatal("no loadouts")
	}
	if req := snap.Requires("overture-region"); len(req) != 1 || req[0] != "runtime-map-assets" {
		t.Fatalf("requires: %v", req)
	}
}

func TestMergePatch(t *testing.T) {
	got, err := MergePatch(json.RawMessage(`{"a":1,"b":{"c":2,"d":3},"e":[1]}`), json.RawMessage(`{"b":{"c":null,"x":4},"e":[2],"f":"y"}`))
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	_ = json.Unmarshal(got, &g)
	_ = json.Unmarshal([]byte(`{"a":1,"b":{"d":3,"x":4},"e":[2],"f":"y"}`), &w)
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("got %s want %s", gb, wb)
	}
}

func TestSyncVerifiesSignatureAndVersion(t *testing.T) {
	pub, priv, err := minisign.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, _ := minisign.GenerateKey(nil)
	mk := func(version string) []byte {
		f := File{SchemaVersion: 1, Version: version, BuiltAt: time.Now().UTC(), Supplies: []Supply{{ID: "a", Title: version}}, Loadouts: []Loadout{}}
		b, _ := json.Marshal(f)
		return b
	}
	files := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path[1:]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	publish := func(version string, key minisign.PrivateKey) {
		data := mk(version)
		files["catalog.json"] = data
		files["catalog.json.minisig"] = minisign.Sign(key, data)
	}
	s := &Store{Dir: t.TempDir(), PublicKey: pub.String()}

	publish("20250101T000000Z", priv)
	if res, _, err := s.Sync(context.Background(), srv.URL); err != nil || res != "updated" {
		t.Fatalf("first sync: %v %v", res, err)
	}
	if res, _, err := s.Sync(context.Background(), srv.URL); err != nil || res != "not_modified" {
		t.Fatalf("same version: %v %v", res, err)
	}
	publish("20240101T000000Z", priv)
	if _, _, err := s.Sync(context.Background(), srv.URL); err == nil {
		t.Fatal("older manifest accepted")
	}
	publish("20260101T000000Z", otherPriv)
	if _, _, err := s.Sync(context.Background(), srv.URL); err == nil {
		t.Fatal("manifest signed with another key accepted")
	}
	if s.Snapshot().Version() != "20250101T000000Z" || s.LastSync().Result != "failed" {
		t.Fatalf("state after failures: %s %s", s.Snapshot().Version(), s.LastSync().Result)
	}
	publish("20260101T000000Z", priv)
	if res, changed, err := s.Sync(context.Background(), srv.URL); err != nil || res != "updated" || len(changed) != 1 {
		t.Fatalf("newer: %v %v %v", res, changed, err)
	}

	// A restart loads the synced copy from disk and checks its signature.
	s2 := &Store{Dir: s.Dir, PublicKey: pub.String()}
	if err := s2.Load(); err != nil || s2.Snapshot().Version() != "20260101T000000Z" || s2.Snapshot().Source != "synced" {
		t.Fatalf("reload: %v", err)
	}
	_ = os.WriteFile(filepath.Join(s.Dir, "catalog.json"), mk("20990101T000000Z"), 0o644)
	if err := (&Store{Dir: s.Dir, PublicKey: pub.String()}).Load(); err == nil {
		t.Fatal("tampered manifest loaded")
	}
}
