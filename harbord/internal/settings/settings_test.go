package settings

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func TestPatch(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := Open(ctx, db, "https://example.org/catalog/")
	if err != nil {
		t.Fatal(err)
	}
	var seen model.Settings
	s.OnChange(func(v model.Settings) { seen = v })
	if _, err := s.Patch(ctx, []byte(`{"downloads":{"bandwidth_limit_bps":5}}`)); err == nil {
		t.Fatal("accepted a bandwidth limit below the minimum")
	}
	if _, err := s.Patch(ctx, []byte(`{"bogus":1}`)); err == nil {
		t.Fatal("accepted an unknown member")
	}
	v, err := s.Patch(ctx, []byte(`{"downloads":{"bandwidth_limit_bps":200000,"default_window":{"start":"01:00","end":"05:00"}},"storage":{"reserve_percent":15}}`))
	if err != nil {
		t.Fatal(err)
	}
	if *v.Downloads.BandwidthLimitBps != 200000 || v.Storage.ReservePercent != 15 || v.Downloads.MaxSmallDownloads != 3 || seen.Storage.ReservePercent != 15 {
		t.Fatalf("%+v", v)
	}
	v, err = s.Patch(ctx, []byte(`{"downloads":{"bandwidth_limit_bps":null,"default_window":null}}`))
	if err != nil || v.Downloads.BandwidthLimitBps != nil || v.Downloads.DefaultWindow != nil {
		t.Fatalf("clearing: %v %+v", err, v)
	}
	s2, err := Open(ctx, db, "https://example.org/catalog/")
	if err != nil || s2.Get().Storage.ReservePercent != 15 {
		t.Fatalf("reload: %v %+v", err, s2.Get())
	}
}
