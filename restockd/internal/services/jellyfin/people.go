package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/atiannicelli/restock/restockd/internal/ids"
	"github.com/atiannicelli/restock/restockd/internal/problem"
	"github.com/atiannicelli/restock/restockd/internal/supervisor"
)

// Person is someone in the household with their own media accounts. Restock has no accounts of its own: each person
// gets an account in each media app (Jellyfin now; Immich can be added to Accounts later), created from the Mac app.
type Person struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	CreatedAt time.Time      `json:"created_at"`
	Accounts  PersonAccounts `json:"accounts"`
}

// PersonAccounts are a person's accounts in each media app.
type PersonAccounts struct {
	Jellyfin *Account `json:"jellyfin"`
}

// Account is one app account.
type Account struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

// ready returns the API key when Jellyfin is running and set up, else a 503 the admin API passes on.
func (s *Service) ready(ctx context.Context) (string, error) {
	if s.proc.State() != supervisor.Running {
		return "", problem.New(http.StatusServiceUnavailable, "media_not_ready", "Jellyfin isn't running.")
	}
	st := s.state(ctx)
	if st.APIKey == "" || st.SetupAt == nil {
		return "", problem.New(http.StatusServiceUnavailable, "media_not_ready", "Jellyfin is still being set up.")
	}
	return st.APIKey, nil
}

// People returns the people list.
func (s *Service) People(ctx context.Context) ([]Person, error) {
	var out []Person
	if s.kv != nil {
		if _, err := s.kv.GetKV(ctx, peopleKey, &out); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []Person{}
	}
	return out, nil
}

func (s *Service) savePeople(ctx context.Context, ps []Person) error {
	if s.kv == nil {
		return nil
	}
	return s.kv.PutKV(context.WithoutCancel(ctx), peopleKey, ps)
}

// validName checks a person's name, which is also their Jellyfin user name.
func validName(name string) error {
	n := len([]rune(name))
	if n == 0 || n > 64 {
		return problem.InvalidParams("A name has 1 to 64 characters.",
			problem.FieldError{Pointer: "/name", Message: "must be 1 to 64 characters"})
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -'._@+", r) {
			return problem.InvalidParams("A name can have letters, numbers, spaces and - ' . _ @ +.",
				problem.FieldError{Pointer: "/name", Message: fmt.Sprintf("can't contain %q", r)})
		}
	}
	if strings.EqualFold(name, householdName) || strings.EqualFold(name, adminUser) {
		return problem.Conflict("person_exists", name+" is one of the accounts Restock creates itself.")
	}
	return nil
}

// AddPerson adds a person and creates their Jellyfin account with a new password, which is returned only now. A
// disabled Jellyfin account with the same name (someone removed earlier) is enabled again with the new password.
func (s *Service) AddPerson(ctx context.Context, name string) (Person, string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if err := validName(name); err != nil {
		return Person{}, "", err
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	people, err := s.People(ctx)
	if err != nil {
		return Person{}, "", err
	}
	if slices.ContainsFunc(people, func(p Person) bool { return strings.EqualFold(p.Name, name) }) {
		return Person{}, "", problem.Conflict("person_exists", name+" is already on the list.")
	}
	key, err := s.ready(ctx)
	if err != nil {
		return Person{}, "", err
	}
	us, err := s.users(ctx, key)
	if err != nil {
		return Person{}, "", err
	}
	password := newPassword()
	u, exists := findUser(us, name)
	switch {
	case exists && !u.disabled():
		return Person{}, "", problem.Conflict("account_exists",
			"Jellyfin already has an account called "+u.Name+". Pick another name, or remove that account in Jellyfin first.")
	case exists:
		if err := s.setPolicy(ctx, key, u.ID, func(p map[string]any) { p["IsDisabled"] = false }); err != nil {
			return Person{}, "", err
		}
		if err := s.setPassword(ctx, key, u.ID, password); err != nil {
			return Person{}, "", err
		}
	default:
		if err := s.call(ctx, http.MethodPost, "/Users/New", nil, key, map[string]any{"Name": name, "Password": password}, &u); err != nil {
			return Person{}, "", fmt.Errorf("create the Jellyfin account: %w", err)
		}
	}
	p := Person{ID: ids.New(ids.Person), Name: name, CreatedAt: s.now().UTC(),
		Accounts: PersonAccounts{Jellyfin: &Account{UserID: u.ID, Username: u.Name}}}
	if err := s.savePeople(ctx, append(people, p)); err != nil {
		return Person{}, "", err
	}
	return p, password, nil
}

// RemovePerson disables the person's Jellyfin account, keeping their watch history in case they come back, and
// takes them off the list.
func (s *Service) RemovePerson(ctx context.Context, id string) error {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	people, err := s.People(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(people, func(p Person) bool { return p.ID == id })
	if i < 0 {
		return problem.NotFound("No person " + id + ".")
	}
	if a := people[i].Accounts.Jellyfin; a != nil {
		key, err := s.ready(ctx)
		if err != nil {
			return err
		}
		err = s.setPolicy(ctx, key, a.UserID, func(p map[string]any) { p["IsDisabled"] = true })
		if err != nil && statusOf(err) != http.StatusNotFound {
			return fmt.Errorf("disable the Jellyfin account: %w", err)
		}
	}
	return s.savePeople(ctx, slices.Delete(people, i, i+1))
}

// ResetPassword gives the person's Jellyfin account a new password, returned only now.
func (s *Service) ResetPassword(ctx context.Context, id string) (Person, string, error) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	people, err := s.People(ctx)
	if err != nil {
		return Person{}, "", err
	}
	i := slices.IndexFunc(people, func(p Person) bool { return p.ID == id })
	if i < 0 {
		return Person{}, "", problem.NotFound("No person " + id + ".")
	}
	a := people[i].Accounts.Jellyfin
	if a == nil {
		return Person{}, "", problem.Conflict("account_missing", people[i].Name+" has no Jellyfin account.")
	}
	key, err := s.ready(ctx)
	if err != nil {
		return Person{}, "", err
	}
	password := newPassword()
	if err := s.setPassword(ctx, key, a.UserID, password); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return Person{}, "", problem.Conflict("account_missing", "The Jellyfin account of "+people[i].Name+" was deleted in Jellyfin.")
		}
		return Person{}, "", err
	}
	return people[i], password, nil
}
