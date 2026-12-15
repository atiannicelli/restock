package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

func TestDocsAndPaging(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var made []string
	for i := 0; i < 5; i++ {
		id := ids.New(ids.Alert)
		made = append(made, id)
		state := "open"
		if i%2 == 1 {
			state = "resolved"
		}
		if err := db.Put(ctx, KindAlert, id, model.Alert{ID: id, State: state, Count: 1}); err != nil {
			t.Fatal(err)
		}
	}
	var a model.Alert
	if err := db.Get(ctx, KindAlert, made[2], &a); err != nil || a.ID != made[2] {
		t.Fatalf("get: %v %+v", err, a)
	}
	open, err := List[model.Alert](ctx, db, KindAlert, Query{Where: "json_extract(data, '$.state') = ?", Args: []any{"open"}})
	if err != nil || len(open) != 3 {
		t.Fatalf("filter: %v %d", err, len(open))
	}
	idOf := func(a model.Alert) string { return a.ID }
	p1, next, err := Page[model.Alert](ctx, db, KindAlert, Query{Desc: true, Limit: 2}, idOf)
	if err != nil || len(p1) != 2 || next == nil || p1[0].ID != made[4] {
		t.Fatalf("page1: %v %v %v", err, p1, next)
	}
	p2, next, _ := Page[model.Alert](ctx, db, KindAlert, Query{Desc: true, Limit: 2, After: *next}, idOf)
	p3, end, _ := Page[model.Alert](ctx, db, KindAlert, Query{Desc: true, Limit: 2, After: *next}, idOf)
	if len(p2) != 2 || p2[0].ID != made[2] || len(p3) != 1 || p3[0].ID != made[0] || end != nil {
		t.Fatalf("paging: %v %v %v", p2, p3, end)
	}
	if err := db.Delete(ctx, KindAlert, made[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(ctx, KindAlert, made[0], &a); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestStoreEntryKeepsInternalFields(t *testing.T) {
	ctx := context.Background()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &model.StoreEntry{ID: "stk_1", SupplyID: "nhs-medicines"}
	e.Internal.Path = "library/stk_1/2025-01"
	if err := db.Put(ctx, KindStore, e.ID, e); err != nil {
		t.Fatal(err)
	}
	got, err := List[*model.StoreEntry](ctx, db, KindStore, Query{})
	if err != nil || len(got) != 1 || got[0].Internal.Path != e.Internal.Path {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestKVAndLogs(t *testing.T) {
	ctx := context.Background()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var s model.Settings
	if ok, _ := db.GetKV(ctx, "settings", &s); ok {
		t.Fatal("unexpected settings")
	}
	if err := db.PutKV(ctx, "settings", model.DefaultSettings("https://x/")); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.GetKV(ctx, "settings", &s); !ok || err != nil || s.Manifest.URL != "https://x/" {
		t.Fatalf("%v %v %+v", ok, err, s)
	}
	for _, m := range []string{"a", "b", "c"} {
		if err := db.AppendLog(ctx, KindJob, "job_1", "info", m); err != nil {
			t.Fatal(err)
		}
	}
	lines, err := db.Logs(ctx, KindJob, "job_1", 1, 0)
	if err != nil || len(lines) != 2 || lines[0].Message != "b" {
		t.Fatalf("%v %+v", err, lines)
	}
}
