package immich

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
	"golang.org/x/text/unicode/norm"
)

// Immich accounts for the People list (jellyfin.AccountProvider). Each person logs in with <slug>@restock.local.

type user struct {
	ID        string  `json:"id"`
	Email     string  `json:"email"`
	Name      string  `json:"name"`
	DeletedAt *string `json:"deletedAt"`
}

// Email returns the Immich login of a person: their name as a lowercase ASCII slug at harbor.local.
func Email(name string) string {
	var sb strings.Builder
	dash := false
	for _, r := range norm.NFKD.String(strings.ToLower(name)) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			sb.WriteRune(r)
			dash = false
		case unicode.Is(unicode.Mn, r):
		case !dash && sb.Len() > 0:
			sb.WriteByte('-')
			dash = true
		}
	}
	slug := strings.Trim(sb.String(), "-")
	if slug == "" {
		slug = "person"
	}
	// The domain is the pre-rename one on purpose; see AdminEmail.
	return slug + "@restock.local"
}

func (s *Service) users(ctx context.Context, key string) ([]user, error) {
	var us []user
	err := s.call(ctx, http.MethodGet, "/admin/users?withDeleted=true", auth{key: key}, nil, &us)
	return us, err
}

// CreateAccount creates the person's Immich account with password, or restores a removed one with the same email,
// keeping its photos.
func (s *Service) CreateAccount(ctx context.Context, name, password string) (jellyfin.Account, error) {
	key, err := s.ready(ctx)
	if err != nil {
		return jellyfin.Account{}, err
	}
	email := Email(name)
	if strings.EqualFold(email, AdminEmail) {
		return jellyfin.Account{}, problem.Conflict("account_exists", name+" is the login of Immich's administrator.")
	}
	us, err := s.users(ctx, key)
	if err != nil {
		return jellyfin.Account{}, fmt.Errorf("list the Immich accounts: %w", err)
	}
	for _, u := range us {
		if !strings.EqualFold(u.Email, email) {
			continue
		}
		if u.DeletedAt == nil {
			return jellyfin.Account{}, problem.Conflict("account_exists",
				"Immich already has an account "+u.Email+". Pick another name, or delete that account in Immich first.")
		}
		if err := s.call(ctx, http.MethodPost, "/admin/users/"+url.PathEscape(u.ID)+"/restore", auth{key: key}, nil, nil); err != nil {
			return jellyfin.Account{}, fmt.Errorf("restore the Immich account: %w", err)
		}
		if err := s.SetPassword(ctx, u.ID, password); err != nil {
			return jellyfin.Account{}, err
		}
		return jellyfin.Account{UserID: u.ID, Username: u.Email}, nil
	}
	var u user
	body := map[string]any{"email": email, "name": name, "password": password, "shouldChangePassword": false}
	if err := s.call(ctx, http.MethodPost, "/admin/users", auth{key: key}, body, &u); err != nil {
		return jellyfin.Account{}, fmt.Errorf("create the Immich account: %w", err)
	}
	return jellyfin.Account{UserID: u.ID, Username: u.Email}, nil
}

// DisableAccount deletes the account in Immich without force. Snug Harbor sets Immich's delete delay to 100 years, so
// the photos stay and the account can be restored.
func (s *Service) DisableAccount(ctx context.Context, id string) error {
	key, err := s.ready(ctx)
	if err != nil {
		return err
	}
	err = s.call(ctx, http.MethodDelete, "/admin/users/"+url.PathEscape(id), auth{key: key}, map[string]any{"force": false}, nil)
	if err != nil && !isStatus(err, http.StatusNotFound) && !isStatus(err, http.StatusBadRequest) {
		return fmt.Errorf("delete the Immich account: %w", err)
	}
	return nil
}

// SetPassword sets the account's password.
func (s *Service) SetPassword(ctx context.Context, id, password string) error {
	key, err := s.ready(ctx)
	if err != nil {
		return err
	}
	err = s.call(ctx, http.MethodPut, "/admin/users/"+url.PathEscape(id), auth{key: key},
		map[string]any{"password": password, "shouldChangePassword": false}, nil)
	if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusBadRequest) {
		return problem.Conflict("account_missing", "That Immich account was deleted in Immich.")
	}
	if err != nil {
		return fmt.Errorf("set the Immich password: %w", err)
	}
	return nil
}
