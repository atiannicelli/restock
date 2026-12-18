package kiwix

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

type recAlerts struct {
	mu       sync.Mutex
	raised   []model.Subject
	messages []string
	resolved []model.Subject
}

func (r *recAlerts) Raise(_ context.Context, _, _, _, msg string, s model.Subject) *model.Alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.raised, r.messages = append(r.raised, s), append(r.messages, msg)
	return &model.Alert{}
}

func (r *recAlerts) Resolve(_ context.Context, _ string, s model.Subject) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved = append(r.resolved, s)
}

// A book kiwix-serve answers 404 for (macOS keeps it from the drive) raises an alert that names kiwix-serve and the
// setting to change; the alert is resolved once the book opens.
func TestCheckBooksAlertsWhenKiwixCannotOpenABook(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	al := &recAlerts{}
	h.svc.alerts = al

	rt := h.runtime()
	if err := h.svc.Activate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	wiki := h.books(storeWiki, "survival-wiki", "survival_en_all_maxi_2026-10.zim", newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xa1, true))
	h.fake.setBooks() // kiwix-serve knows no books: it could not open the file
	if err := h.svc.Activate(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Running)

	h.svc.CheckBooks(ctx)
	if len(al.raised) != 1 || al.raised[0].StoreID != storeWiki || al.raised[0].SupplyID != "survival-wiki" || al.raised[0].ServiceID != ServiceID {
		t.Fatalf("raised = %+v", al.raised)
	}
	for _, want := range []string{"Survival Wiki", "Full Disk Access", "kiwix-serve"} {
		if !strings.Contains(al.messages[0], want) {
			t.Errorf("message %q lacks %q", al.messages[0], want)
		}
	}
	if len(al.resolved) != 0 {
		t.Errorf("resolved too early: %+v", al.resolved)
	}

	h.fake.setBooks("survival_en_all_maxi") // access granted, kiwix-serve restarted
	h.fake.mu.Lock()
	h.fake.contentHits = 0
	h.fake.mu.Unlock()
	h.svc.CheckBooks(ctx)
	if len(al.resolved) != 1 || al.resolved[0].StoreID != storeWiki || al.resolved[0].SupplyID != "survival-wiki" {
		t.Fatalf("resolved = %+v", al.resolved)
	}
	h.fake.mu.Lock()
	hits := h.fake.contentHits
	h.fake.mu.Unlock()
	if hits != 0 {
		t.Errorf("healthy CheckBooks hit /content/ %d times, want 0 (OPDS catalog only)", hits)
	}
	h.svc.CheckBooks(ctx)
	if len(al.raised) != 1 || len(al.resolved) != 1 {
		t.Errorf("a healthy library raised %d / resolved %d alerts, want no more", len(al.raised), len(al.resolved))
	}
}

// A busy or erroring kiwix-serve must not trigger false Full Disk Access alerts.
func TestCheckBooksIgnoresTransientServerErrors(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	al := &recAlerts{}
	h.svc.alerts = al

	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	wiki := h.books(storeWiki, "survival-wiki", "survival_en_all_maxi_2026-10.zim", newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xa1, true))
	h.fake.setBooks()
	if err := h.svc.Activate(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Running)

	h.fake.mu.Lock()
	h.fake.catalogFail = true
	h.fake.mu.Unlock()
	h.svc.CheckBooks(ctx)
	if len(al.raised) != 0 {
		t.Fatalf("catalog 503 raised alerts: %+v", al.raised)
	}

	h.fake.mu.Lock()
	h.fake.catalogFail = false
	h.fake.contentError = true
	h.fake.mu.Unlock()
	h.svc.CheckBooks(ctx)
	if len(al.raised) != 0 {
		t.Fatalf("content 500 raised alerts: %+v", al.raised)
	}
}

func TestCheckBooksIsQuietWhileKiwixIsNotRunning(t *testing.T) {
	h := newHarness(t)
	al := &recAlerts{}
	h.svc.alerts = al
	h.svc.CheckBooks(context.Background())
	if len(al.raised)+len(al.resolved) != 0 {
		t.Errorf("alerts = %+v %+v", al.raised, al.resolved)
	}
}
