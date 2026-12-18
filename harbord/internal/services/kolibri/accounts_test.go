package kolibri

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

type fakeKolibriAuth struct {
	mu       sync.Mutex
	users    map[string]facilityUser
	deleted  map[string]facilityUser
	pass     map[string]string
	nextID   int
	adminPwd string
}

func (f *fakeKolibriAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, RootPath)
	if p == "/api/public/info/" {
		_, _ = w.Write([]byte(`{"application":"kolibri"}`))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case p == "/api/auth/session/current/" && r.Method == http.MethodGet:
		http.SetCookie(w, &http.Cookie{Name: "kolibri_csrftoken", Value: "tok123", Path: "/"})
		_, _ = w.Write([]byte(`{"id":"current"}`))
	case p == "/api/auth/session/current/" && r.Method == http.MethodDelete:
		_, _ = w.Write([]byte(`[]`))
	case p == "/api/auth/session/" && r.Method == http.MethodPost:
		if r.Header.Get("X-CSRFToken") != "tok123" {
			http.Error(w, "bad csrf", http.StatusForbidden)
			return
		}
		var req struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Username != adminUser || req.Password != f.adminPwd {
			http.Error(w, "bad creds", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "kolibri", Value: "sess123", Path: "/"})
		_, _ = w.Write([]byte(`{"id":"current","facility_id":"fac_1"}`))
	case p == "/api/auth/facilityuser/" && r.Method == http.MethodGet:
		q := strings.ToLower(r.URL.Query().Get("search"))
		out := []facilityUser{}
		for _, u := range f.users {
			if q == "" || strings.Contains(strings.ToLower(u.Username), q) {
				out = append(out, u)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case p == "/api/auth/deletedfacilityuser/" && r.Method == http.MethodGet:
		q := strings.ToLower(r.URL.Query().Get("search"))
		out := []facilityUser{}
		for _, u := range f.deleted {
			if q == "" || strings.Contains(strings.ToLower(u.Username), q) {
				out = append(out, u)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case p == "/api/auth/deletedfacilityuser/restore/" && r.Method == http.MethodPost:
		id := r.URL.Query().Get("by_ids")
		u, ok := f.deleted[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		delete(f.deleted, id)
		f.users[id] = u
		w.WriteHeader(http.StatusNoContent)
	case p == "/api/auth/facilityuser/" && r.Method == http.MethodPost:
		var req struct {
			Username string `json:"username"`
			FullName string `json:"full_name"`
			Password string `json:"password"`
			Facility string `json:"facility"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.nextID++
		id := "usr_" + string(rune('0'+f.nextID))
		u := facilityUser{ID: id, Username: req.Username, FullName: req.FullName, Facility: req.Facility}
		f.users[id] = u
		f.pass[id] = req.Password
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(u)
	case strings.HasPrefix(p, "/api/auth/facilityuser/") && r.Method == http.MethodPatch:
		id := strings.Trim(strings.TrimPrefix(p, "/api/auth/facilityuser/"), "/")
		u, ok := f.users[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Password string `json:"password"`
			FullName string `json:"full_name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Password != "" {
			f.pass[id] = req.Password
		}
		if req.FullName != "" {
			u.FullName = req.FullName
			f.users[id] = u
		}
		_ = json.NewEncoder(w).Encode(u)
	case strings.HasPrefix(p, "/api/auth/facilityuser/") && r.Method == http.MethodDelete:
		id := strings.Trim(strings.TrimPrefix(p, "/api/auth/facilityuser/"), "/")
		u, ok := f.users[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		delete(f.users, id)
		f.deleted[id] = u
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestUsernameSlug(t *testing.T) {
	cases := map[string]string{
		"Alex":        "alex",
		"Alex Smith":  "alex_smith",
		"José García": "jose_garcia",
		"  ---  ":     "learner",
	}
	for in, want := range cases {
		if got := Username(in); got != want {
			t.Errorf("Username(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKolibriAccountsLifecycle(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	if h.svc.Stowed() {
		t.Fatal("expected not stowed before activation")
	}

	fake := &fakeKolibriAuth{
		users:   map[string]facilityUser{},
		deleted: map[string]facilityUser{},
		pass:    map[string]string{},
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	h.svc.base = srv.URL

	if err := h.svc.Activate(ctx, h.python()); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	khan := h.channel(storeKhan, "kolibri-khan-academy-en", chanKhan, "Khan Academy", "Courses.")
	if err := h.svc.Activate(ctx, khan); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Running)
	if !h.svc.Stowed() {
		t.Fatal("expected Stowed() == true")
	}
	_, adminPwd, _ := h.svc.AdminCredentials(ctx)
	fake.mu.Lock()
	fake.adminPwd = adminPwd
	fake.mu.Unlock()

	// CreateAccount
	acc, err := h.svc.CreateAccount(ctx, "Alex Smith", "pass-1")
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if acc.Username != "alex_smith" || acc.UserID == "" {
		t.Fatalf("account = %+v", acc)
	}

	// Duplicate active account -> 409 account_exists
	if _, err := h.svc.CreateAccount(ctx, "Alex Smith", "pass-2"); err == nil {
		t.Fatal("expected conflict on duplicate username")
	} else {
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != "account_exists" {
			t.Fatalf("err = %v, want account_exists", err)
		}
	}

	// SetPassword
	if err := h.svc.SetPassword(ctx, acc.UserID, "pass-2"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	fake.mu.Lock()
	if got := fake.pass[acc.UserID]; got != "pass-2" {
		t.Errorf("password = %q, want pass-2", got)
	}
	fake.mu.Unlock()

	// DisableAccount (soft-delete) then re-create restores the same UserID
	if err := h.svc.DisableAccount(ctx, acc.UserID); err != nil {
		t.Fatalf("DisableAccount: %v", err)
	}
	restored, err := h.svc.CreateAccount(ctx, "Alex Smith", "pass-3")
	if err != nil {
		t.Fatalf("restore CreateAccount: %v", err)
	}
	if restored.UserID != acc.UserID {
		t.Errorf("restored id = %s, want %s", restored.UserID, acc.UserID)
	}
	fake.mu.Lock()
	if got := fake.pass[acc.UserID]; got != "pass-3" {
		t.Errorf("restored password = %q, want pass-3", got)
	}
	fake.mu.Unlock()

	// Reserved admin username rejected
	if _, err := h.svc.CreateAccount(ctx, "Harbor", "x"); err == nil {
		t.Fatal("expected conflict on admin username")
	}
}
