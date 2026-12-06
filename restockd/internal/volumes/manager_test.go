package volumes

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/restock/restockd/internal/store"
)

func TestManager(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	disc := &DevDiscoverer{Dirs: []string{a, b}, Capacity: 1000e9, Free: 500e9}
	m := NewManager(disc, db, nil, nil, func(id string) (int64, int) { return 7, 1 }, func() (float64, int64) { return 10, 20e9 })
	if err := m.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	vs := m.List()
	if len(vs) != 2 {
		t.Fatalf("got %d volumes", len(vs))
	}
	if !vs[0].Primary || vs[0].Kind != "internal" || !vs[0].HoldsModels || vs[1].Primary {
		t.Fatalf("defaults: %+v", vs)
	}
	if vs[0].ReserveBytes != 100e9 || vs[0].EntryCount != 1 || vs[0].RestockUsedBytes != 7 {
		t.Fatalf("view: %+v", vs[0])
	}
	if _, err := m.Release(ctx, vs[1].ID); err == nil {
		t.Fatal("released a volume with entries")
	}
	if _, err := m.SetPrimary(ctx, vs[1].ID); err != nil {
		t.Fatal(err)
	}
	if m.Primary() != vs[1].ID {
		t.Fatal("primary not moved")
	}
	o := int64(5e9)
	v, err := m.SetReserveOverride(ctx, vs[1].ID, &o)
	if err != nil || v.ReserveBytes != 5e9 {
		t.Fatalf("override: %v %+v", err, v)
	}

	// A fresh manager remembers the records; an unmounted volume stays listed as offline.
	m2 := NewManager(&DevDiscoverer{Dirs: []string{b}}, db, nil, nil, nil, nil)
	if err := m2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m2.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	vs2 := m2.List()
	if len(vs2) != 2 || vs2[1].State != "offline" || vs2[1].MountPoint != nil || m2.Primary() != vs[1].ID {
		t.Fatalf("reload: %+v", vs2)
	}
	if m2.Online(vs[0].ID) {
		t.Fatal("unmounted volume reported online")
	}
}

func TestUpdateManifest(t *testing.T) {
	root := t.TempDir()
	if err := UpdateManifest(root, func(m *Manifest) error {
		m.Entries["s1"] = ManifestEntry{StockID: "s1", Bytes: 3}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(root)
	if err != nil || m.Entries["s1"].Bytes != 3 || m.VolumeID == "" {
		t.Fatalf("%v %+v", err, m)
	}
}
