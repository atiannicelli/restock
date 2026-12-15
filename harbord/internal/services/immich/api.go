package immich

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const (
	// AdminEmail is the Immich administrator Snug Harbor creates. Immich logs in by email, and nothing is ever mailed.
	// The domain keeps its old name on purpose: accounts made before the rename live under @restock.local, and
	// renaming it would orphan them.
	AdminEmail = "admin@restock.local"
	adminName  = "Snug Harbor"
	apiKeyName = "harbord"
	// deleteDelayDays keeps a removed person's photos until the admin deletes the account in Immich's admin pages.
	deleteDelayDays = 36500
)

// apiError is a non-2xx answer from Immich.
type apiError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("immich %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func isStatus(err error, code int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == code
}

// auth is how a call authenticates: an API key or a login token.
type auth struct{ key, token string }

// call sends a JSON request to Immich's API (path without /api) and decodes the JSON answer into out.
func (s *Service) call(ctx context.Context, method, path string, a auth, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+"/api"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.key != "" {
		req.Header.Set("x-api-key", a.key)
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message any `json:"message"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Message != nil {
			msg = fmt.Sprint(e.Message)
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &apiError{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

// serverVersion is the running server's version, such as "v3.4.2".
func (s *Service) serverVersion(ctx context.Context) (string, error) {
	var v struct{ Major, Minor, Patch int }
	if err := s.call(ctx, http.MethodGet, "/server/version", auth{}, nil, &v); err != nil {
		return "", err
	}
	return "v" + strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch), nil
}

type serverConfig struct {
	IsInitialized    bool   `json:"isInitialized"`
	MapLightStyleURL string `json:"mapLightStyleUrl"`
}

// ensureSetup runs setup and records the outcome for GET /photos. Run calls it every 30 seconds while Immich runs;
// once Immich is set up, a run only checks the API key and the map style.
func (s *Service) ensureSetup(ctx context.Context) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	err := s.setup(ctx)
	s.mu.Lock()
	failedBefore := s.setupErr != ""
	if err != nil {
		s.setupErr = err.Error()
	} else {
		s.setupErr = ""
	}
	s.mu.Unlock()
	if s.alerts == nil {
		return
	}
	subj := model.Subject{ServiceID: ServiceID}
	switch {
	case err != nil:
		s.log.Warn("immich: setup", "err", err)
		s.alerts.Raise(ctx, alerts.MediaSetupFailed, alerts.Warning, "Photos setup didn't finish",
			"Snug Harbor couldn't finish setting up Immich: "+err.Error(), subj)
	case failedBefore:
		s.alerts.Resolve(ctx, alerts.MediaSetupFailed, subj)
	}
}

// setup creates Immich's administrator, which Snug Harbor owns, gets an API key, applies the one-time server settings
// and points the map at Snug Harbor's own styles. Each step checks Immich first, so setup can run again at any time.
func (s *Service) setup(ctx context.Context) error {
	var sc serverConfig
	if err := s.call(ctx, http.MethodGet, "/server/config", auth{}, nil, &sc); err != nil {
		return err
	}
	if !sc.IsInitialized {
		st, err := s.update(ctx, func(x *state) {
			if x.AdminPassword == "" {
				x.AdminEmail, x.AdminPassword = AdminEmail, newPassword()
			}
			x.APIKey = ""
		})
		if err != nil {
			return err
		}
		body := map[string]string{"email": st.AdminEmail, "password": st.AdminPassword, "name": adminName}
		if err := s.call(ctx, http.MethodPost, "/auth/admin-sign-up", auth{}, body, nil); err != nil {
			return fmt.Errorf("create the admin account: %w", err)
		}
	}
	key, err := s.key(ctx)
	if err != nil {
		return err
	}
	if st := s.state(ctx); !st.Configured {
		if err := s.patchConfig(ctx, key, func(c map[string]any) {
			sub(c, "newVersionCheck")["enabled"] = false
			sub(c, "user")["deleteDelay"] = deleteDelayDays
		}); err != nil {
			return fmt.Errorf("apply the server settings: %w", err)
		}
		if _, err := s.update(ctx, func(x *state) { x.Configured = true }); err != nil {
			return err
		}
	}
	if err := s.syncMapStyle(ctx, key, sc.MapLightStyleURL); err != nil {
		return fmt.Errorf("point the map at Snug Harbor's maps: %w", err)
	}
	if st := s.state(ctx); st.SetupAt != nil {
		return nil
	}
	now := s.now().UTC()
	_, err = s.update(ctx, func(x *state) { x.SetupAt = &now })
	return err
}

// key returns harbord's API key, checking the stored one and making a new one when Immich no longer has it.
func (s *Service) key(ctx context.Context) (string, error) {
	st := s.state(ctx)
	if st.APIKey != "" {
		err := s.call(ctx, http.MethodGet, "/users/me", auth{key: st.APIKey}, nil, nil)
		if err == nil {
			return st.APIKey, nil
		}
		if !isStatus(err, http.StatusUnauthorized) && !isStatus(err, http.StatusForbidden) {
			return "", err
		}
	}
	if st.AdminPassword == "" {
		return "", errors.New("Immich already has an administrator that Snug Harbor didn't create; " +
			"Snug Harbor can't manage it")
	}
	var login struct {
		AccessToken string `json:"accessToken"`
	}
	if err := s.call(ctx, http.MethodPost, "/auth/login", auth{},
		map[string]string{"email": st.AdminEmail, "password": st.AdminPassword}, &login); err != nil {
		return "", fmt.Errorf("log in as the admin: %w", err)
	}
	var created struct {
		Secret string `json:"secret"`
	}
	if err := s.call(ctx, http.MethodPost, "/api-keys", auth{token: login.AccessToken},
		map[string]any{"name": apiKeyName, "permissions": []string{"all"}}, &created); err != nil {
		return "", fmt.Errorf("create an API key: %w", err)
	}
	if created.Secret == "" {
		return "", errors.New("immich: the new API key has no secret")
	}
	_ = s.call(ctx, http.MethodPost, "/auth/logout", auth{token: login.AccessToken}, nil, nil)
	if _, err := s.update(ctx, func(x *state) { x.APIKey = created.Secret }); err != nil {
		return "", err
	}
	return created.Secret, nil
}

// patchConfig reads Immich's settings, applies fn and writes them back.
func (s *Service) patchConfig(ctx context.Context, key string, fn func(map[string]any)) error {
	var c map[string]any
	if err := s.call(ctx, http.MethodGet, "/system-config", auth{key: key}, nil, &c); err != nil {
		return err
	}
	fn(c)
	return s.call(ctx, http.MethodPut, "/system-config", auth{key: key}, c, nil)
}

// sub returns c[name] as an object, creating it.
func sub(c map[string]any, name string) map[string]any {
	m, ok := c[name].(map[string]any)
	if !ok {
		m = map[string]any{}
		c[name] = m
	}
	return m
}

// syncMapStyle points Immich's map at Snug Harbor's light and dark styles while a map is stocked, so the photo map
// works with no internet. While none is, Immich keeps its own default (tiles.immich.cloud). A style the admin
// changed in Immich since Snug Harbor last set it is left alone.
func (s *Service) syncMapStyle(ctx context.Context, key, current string) error {
	if s.mapStyle == nil {
		return nil
	}
	light, dark, ok := s.mapStyle()
	if !ok || light == "" {
		return nil
	}
	st := s.state(ctx)
	if current == light {
		if st.MapStyle != light {
			_, err := s.update(ctx, func(x *state) { x.MapStyle = light })
			return err
		}
		return nil
	}
	if st.MapStyle != "" && current != st.MapStyle && !strings.Contains(current, "immich.cloud") {
		return nil
	}
	if err := s.patchConfig(ctx, key, func(c map[string]any) {
		m := sub(c, "map")
		m["enabled"], m["lightStyle"], m["darkStyle"] = true, light, dark
	}); err != nil {
		return err
	}
	_, err := s.update(ctx, func(x *state) { x.MapStyle = light })
	return err
}

// passwordAlphabet leaves out letters and digits that are easy to confuse.
const passwordAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// newPassword returns a random password in three groups of four, e.g. "k7mq-x2pa-9fhe", as Jellyfin's are.
func newPassword() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	var sb strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(passwordAlphabet[int(c)%len(passwordAlphabet)])
	}
	return sb.String()
}

// AdminCredentials returns Immich's administrator email and password, once Snug Harbor has created them.
func (s *Service) AdminCredentials(ctx context.Context) (email, password string, ok bool) {
	st := s.state(ctx)
	return st.AdminEmail, st.AdminPassword, st.AdminPassword != ""
}

// ready returns the API key when Immich is running and set up, for account changes.
func (s *Service) ready(ctx context.Context) (string, error) {
	s.mu.Lock()
	srv, running := s.server, s.last.State == "running"
	s.mu.Unlock()
	if srv == nil {
		return "", problem.Conflict("media_not_stocked", "Immich is not stocked.")
	}
	if !running {
		return "", problem.New(http.StatusServiceUnavailable, "media_not_ready", "Immich isn't running.")
	}
	st := s.state(ctx)
	if st.SetupAt == nil || st.APIKey == "" {
		return "", problem.New(http.StatusServiceUnavailable, "media_not_ready", "Immich is still being set up.")
	}
	return st.APIKey, nil
}
