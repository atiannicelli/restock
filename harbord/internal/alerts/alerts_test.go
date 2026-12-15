package alerts

import (
	"context"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func TestRaiseDedupResolve(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(db, nil, nil)
	subj := model.Subject{StoreID: "stk_1"}
	a := m.Raise(ctx, ResupplyFailed, Warning, "t", "m", subj)
	b := m.Raise(ctx, ResupplyFailed, Warning, "t", "m2", subj)
	if a.ID != b.ID || b.Count != 2 {
		t.Fatalf("not deduplicated: %+v %+v", a, b)
	}
	other := m.Raise(ctx, ResupplyFailed, Warning, "t", "m", model.Subject{StoreID: "stk_2"})
	if other.ID == a.ID {
		t.Fatal("different subjects merged")
	}
	if n := m.OpenCount(ctx); n != 2 {
		t.Fatalf("open = %d", n)
	}
	if _, err := m.Acknowledge(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	m.Resolve(ctx, ResupplyFailed, subj)
	list, _, err := m.List(ctx, Resolved, 10, "")
	if err != nil || len(list) != 1 || list[0].ID != a.ID || list[0].ResolvedAt == nil {
		t.Fatalf("resolved list = %+v %v", list, err)
	}
	c := m.Raise(ctx, ResupplyFailed, Warning, "t", "m", subj)
	if c.ID == a.ID {
		t.Fatal("resolved alert reopened instead of a new one")
	}
}
