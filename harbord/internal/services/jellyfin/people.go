package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// Person is someone in the household with their own media accounts. Snug Harbor has no accounts of its own: each person
// gets an account in each stowed media app (Jellyfin and Immich), created from the Mac app.
type Person struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	CreatedAt time.Time      `json:"created_at"`
	Accounts  PersonAccounts `json:"accounts"`
}

// PersonAccounts are a person's accounts in each stowed app.
type PersonAccounts struct {
	Jellyfin *Account `json:"jellyfin"`
	Immich   *Account `json:"immich"`
	Kolibri  *Account `json:"kolibri"`
}

// Account is one app account.
type Account struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

// AccountProvider is another media app that People creates accounts in (Immich). Accounts are created only while
// the app is stowed; a password reset creates the ones that are missing.
type AccountProvider interface {
	Stowed() bool
	// CreateAccount creates (or restores, if removed earlier) the account, with password.
	CreateAccount(ctx context.Context, name, password string) (Account, error)
	// DisableAccount takes the account away while keeping its data.
	DisableAccount(ctx context.Context, userID string) error
	SetPassword(ctx context.Context, userID, password string) error
}

// SetPhotos sets the Immich account provider.
func (s *Service) SetPhotos(p AccountProvider) {
	s.mu.Lock()
	s.photos = p
	s.mu.Unlock()
}

// SetLearn sets the Kolibri account provider.
func (s *Service) SetLearn(p AccountProvider) {
	s.mu.Lock()
	s.learn = p
	s.mu.Unlock()
}

func (s *Service) photosProvider() AccountProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.photos != nil && s.photos.Stowed() {
		return s.photos
	}
	return nil
}

func (s *Service) learnProvider() AccountProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.learn != nil && s.learn.Stowed() {
		return s.learn
	}
	return nil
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
		return problem.Conflict("person_exists", name+" is one of the accounts Snug Harbor creates itself.")
	}
	return nil
}

// createJellyfin creates the person's Jellyfin account, or enables a disabled one with the same name (someone
// removed earlier) with the new password.
func (s *Service) createJellyfin(ctx context.Context, name, password string) (*Account, error) {
	key, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	us, err := s.users(ctx, key)
	if err != nil {
		return nil, err
	}
	u, exists := findUser(us, name)
	switch {
	case exists && !u.disabled():
		return nil, problem.Conflict("account_exists",
			"Jellyfin already has an account called "+u.Name+". Pick another name, or remove that account in Jellyfin first.")
	case exists:
		if err := s.setPolicy(ctx, key, u.ID, func(p map[string]any) { p["IsDisabled"] = false }); err != nil {
			return nil, err
		}
		if err := s.setPassword(ctx, key, u.ID, password); err != nil {
			return nil, err
		}
	default:
		if err := s.call(ctx, http.MethodPost, "/Users/New", nil, key, map[string]any{"Name": name, "Password": password}, &u); err != nil {
			return nil, fmt.Errorf("create the Jellyfin account: %w", err)
		}
	}
	return &Account{UserID: u.ID, Username: u.Name}, nil
}

func (s *Service) disableJellyfin(ctx context.Context, a *Account) error {
	key, err := s.ready(ctx)
	if err != nil {
		return err
	}
	err = s.setPolicy(ctx, key, a.UserID, func(p map[string]any) { p["IsDisabled"] = true })
	if err != nil && statusOf(err) != http.StatusNotFound {
		return fmt.Errorf("disable the Jellyfin account: %w", err)
	}
	return nil
}

func notStowed() error {
	return problem.Conflict("media_not_stowed", "None of Jellyfin, Immich or Kolibri is stowed, so there are no accounts to create.")
}

// AddPerson adds a person and creates their accounts in each stowed app with one new password, which is
// returned only now. If an account can't be created, the ones already created are disabled again.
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
	photos := s.photosProvider()
	learn := s.learnProvider()
	if !s.Stowed() && photos == nil && learn == nil {
		return Person{}, "", notStowed()
	}
	password := newPassword()
	var acc PersonAccounts
	rollback := func() {
		rctx := context.WithoutCancel(ctx)
		if acc.Jellyfin != nil {
			if derr := s.disableJellyfin(rctx, acc.Jellyfin); derr != nil {
				s.log.Warn("disable the Jellyfin account after another app failed", "err", derr)
			}
		}
		if acc.Immich != nil && photos != nil {
			if derr := photos.DisableAccount(rctx, acc.Immich.UserID); derr != nil {
				s.log.Warn("disable the Immich account after another app failed", "err", derr)
			}
		}
		if acc.Kolibri != nil && learn != nil {
			if derr := learn.DisableAccount(rctx, acc.Kolibri.UserID); derr != nil {
				s.log.Warn("disable the Kolibri account after another app failed", "err", derr)
			}
		}
	}
	if s.Stowed() {
		if acc.Jellyfin, err = s.createJellyfin(ctx, name, password); err != nil {
			return Person{}, "", err
		}
	}
	if photos != nil {
		a, err := photos.CreateAccount(ctx, name, password)
		if err != nil {
			rollback()
			return Person{}, "", err
		}
		acc.Immich = &a
	}
	if learn != nil {
		a, err := learn.CreateAccount(ctx, name, password)
		if err != nil {
			rollback()
			return Person{}, "", err
		}
		acc.Kolibri = &a
	}
	p := Person{ID: ids.New(ids.Person), Name: name, CreatedAt: s.now().UTC(), Accounts: acc}
	if err := s.savePeople(ctx, append(people, p)); err != nil {
		return Person{}, "", err
	}
	return p, password, nil
}

// RemovePerson disables the person's accounts, keeping their watch logbook, photos and learning progress in case they
// come back, and takes them off the list.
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
	if a := people[i].Accounts.Jellyfin; a != nil && s.Stowed() {
		if err := s.disableJellyfin(ctx, a); err != nil {
			return err
		}
	}
	if a := people[i].Accounts.Immich; a != nil {
		if photos := s.photosProvider(); photos != nil {
			if err := photos.DisableAccount(ctx, a.UserID); err != nil {
				return err
			}
		}
	}
	if a := people[i].Accounts.Kolibri; a != nil {
		if learn := s.learnProvider(); learn != nil {
			if err := learn.DisableAccount(ctx, a.UserID); err != nil {
				return err
			}
		}
	}
	return s.savePeople(ctx, slices.Delete(people, i, i+1))
}

// ResetPassword gives all the person's accounts one new password, returned only now. It also creates their account
// in an app stowed since they were added.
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
	p := people[i]
	photos := s.photosProvider()
	learn := s.learnProvider()
	if !s.Stowed() && photos == nil && learn == nil {
		return Person{}, "", notStowed()
	}
	password := newPassword()
	if s.Stowed() {
		if a := p.Accounts.Jellyfin; a != nil {
			key, err := s.ready(ctx)
			if err != nil {
				return Person{}, "", err
			}
			if err := s.setPassword(ctx, key, a.UserID, password); err != nil {
				if statusOf(err) == http.StatusNotFound {
					return Person{}, "", problem.Conflict("account_missing", "The Jellyfin account of "+p.Name+" was deleted in Jellyfin.")
				}
				return Person{}, "", err
			}
		} else if p.Accounts.Jellyfin, err = s.createJellyfin(ctx, p.Name, password); err != nil {
			return Person{}, "", err
		}
	}
	if photos != nil {
		if a := p.Accounts.Immich; a != nil {
			if err := photos.SetPassword(ctx, a.UserID, password); err != nil {
				return Person{}, "", err
			}
		} else {
			a, err := photos.CreateAccount(ctx, p.Name, password)
			if err != nil {
				return Person{}, "", err
			}
			p.Accounts.Immich = &a
		}
	}
	if learn != nil {
		if a := p.Accounts.Kolibri; a != nil {
			if err := learn.SetPassword(ctx, a.UserID, password); err != nil {
				return Person{}, "", err
			}
		} else {
			a, err := learn.CreateAccount(ctx, p.Name, password)
			if err != nil {
				return Person{}, "", err
			}
			p.Accounts.Kolibri = &a
		}
	}
	if p.Accounts != people[i].Accounts {
		people[i] = p
		if err := s.savePeople(ctx, people); err != nil {
			return Person{}, "", err
		}
	}
	return p, password, nil
}
