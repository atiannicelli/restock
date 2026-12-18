package kolibri

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// Kolibri learner accounts for the central People list (jellyfin.AccountProvider).

var _ jellyfin.AccountProvider = (*Service)(nil)

type facilityUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	FullName string `json:"full_name"`
	Facility string `json:"facility"`
}

type apiStatusError struct {
	status int
	body   string
}

func (e *apiStatusError) Error() string {
	return fmt.Sprintf("kolibri HTTP %d: %s", e.status, e.body)
}

func isStatus(err error, code int) bool {
	var se *apiStatusError
	return errors.As(err, &se) && se.status == code
}

// Username returns the Kolibri learner login of a person: a lowercase ASCII slug (letters, digits, underscores, up to
// 30 characters, matching Kolibri's username rules).
func Username(name string) string {
	var sb strings.Builder
	sep := false
	for _, r := range norm.NFKD.String(strings.ToLower(name)) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			sb.WriteRune(r)
			sep = false
		case unicode.Is(unicode.Mn, r):
		case !sep && sb.Len() > 0:
			sb.WriteByte('_')
			sep = true
		}
	}
	slug := strings.Trim(sb.String(), "_")
	if len(slug) > 30 {
		slug = strings.TrimRight(slug[:30], "_")
	}
	if slug == "" {
		slug = "learner"
	}
	return slug
}

// Stowed reports whether Kolibri and at least one channel are stowed, so People creates accounts in it.
func (s *Service) Stowed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.python != nil && s.runtime != nil && len(s.channels) > 0
}

type apiSession struct {
	client     *http.Client
	base       string
	facilityID string
}

func (s *Service) openSession(ctx context.Context) (*apiSession, error) {
	if s.proc.State() != supervisor.Running {
		return nil, problem.New(http.StatusServiceUnavailable, "learn_not_ready", "Kolibri isn't running right now.")
	}
	user, pass, ok := s.AdminCredentials(ctx)
	if !ok {
		return nil, problem.New(http.StatusServiceUnavailable, "learn_not_ready", "Kolibri is still being set up.")
	}
	jar, _ := cookiejar.New(nil)
	sess := &apiSession{
		client: &http.Client{Jar: jar, Timeout: 30 * time.Second},
		base:   s.base + RootPath,
	}
	// Prime the CSRF cookie.
	_ = sess.call(ctx, http.MethodGet, "/api/auth/session/current/", nil, nil)

	var resp struct {
		FacilityID string `json:"facility_id"`
	}
	if err := sess.call(ctx, http.MethodPost, "/api/auth/session/", map[string]any{
		"username": user,
		"password": pass,
	}, &resp); err != nil {
		return nil, fmt.Errorf("sign in to Kolibri: %w", err)
	}
	sess.facilityID = resp.FacilityID
	return sess, nil
}

func (sess *apiSession) close(ctx context.Context) {
	_ = sess.call(context.WithoutCancel(ctx), http.MethodDelete, "/api/auth/session/current/", nil, nil)
}

func (sess *apiSession) csrfToken(u *url.URL) string {
	for _, c := range sess.client.Jar.Cookies(u) {
		if c.Name == "kolibri_csrftoken" || c.Name == "csrftoken" {
			return c.Value
		}
	}
	return ""
}

func (sess *apiSession) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	fullURL := sess.base + path
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && method != http.MethodHead {
		if tok := sess.csrfToken(req.URL); tok != "" {
			req.Header.Set("X-CSRFToken", tok)
		}
		req.Header.Set("Referer", sess.base+"/")
	}
	resp, err := sess.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return &apiStatusError{status: resp.StatusCode, body: msg}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func decodeUserList(raw json.RawMessage) ([]facilityUser, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []facilityUser
		return list, json.Unmarshal(trimmed, &list)
	}
	var page struct {
		Results []facilityUser `json:"results"`
	}
	return page.Results, json.Unmarshal(trimmed, &page)
}

func (sess *apiSession) findUsers(ctx context.Context, endpoint, query string) ([]facilityUser, error) {
	var raw json.RawMessage
	if err := sess.call(ctx, http.MethodGet, endpoint+"?search="+url.QueryEscape(query), nil, &raw); err != nil {
		return nil, err
	}
	return decodeUserList(raw)
}

// CreateAccount creates the person's Kolibri learner account with password, or restores a previously removed one with
// the same username, preserving their learning progress.
func (s *Service) CreateAccount(ctx context.Context, name, password string) (jellyfin.Account, error) {
	username := Username(name)
	if strings.EqualFold(username, adminUser) {
		return jellyfin.Account{}, problem.Conflict("account_exists", name+" is the login of Kolibri's administrator.")
	}
	sess, err := s.openSession(ctx)
	if err != nil {
		return jellyfin.Account{}, err
	}
	defer sess.close(ctx)

	active, err := sess.findUsers(ctx, "/api/auth/facilityuser/", username)
	if err != nil {
		return jellyfin.Account{}, fmt.Errorf("list Kolibri accounts: %w", err)
	}
	for _, u := range active {
		if strings.EqualFold(u.Username, username) {
			return jellyfin.Account{}, problem.Conflict("account_exists",
				"Kolibri already has an account "+u.Username+". Pick another name, or delete that account in Kolibri first.")
		}
	}

	deleted, err := sess.findUsers(ctx, "/api/auth/deletedfacilityuser/", username)
	if err == nil {
		for _, u := range deleted {
			if !strings.EqualFold(u.Username, username) {
				continue
			}
			if err := sess.call(ctx, http.MethodPost, "/api/auth/deletedfacilityuser/restore/?by_ids="+url.QueryEscape(u.ID), nil, nil); err != nil {
				return jellyfin.Account{}, fmt.Errorf("restore the Kolibri account: %w", err)
			}
			if err := sess.call(ctx, http.MethodPatch, "/api/auth/facilityuser/"+url.PathEscape(u.ID)+"/", map[string]any{
				"full_name": name,
				"password":  password,
			}, nil); err != nil {
				return jellyfin.Account{}, fmt.Errorf("set the Kolibri password: %w", err)
			}
			return jellyfin.Account{UserID: u.ID, Username: u.Username}, nil
		}
	}

	payload := map[string]any{
		"username":  username,
		"full_name": name,
		"password":  password,
	}
	if sess.facilityID != "" {
		payload["facility"] = sess.facilityID
	}
	var created facilityUser
	if err := sess.call(ctx, http.MethodPost, "/api/auth/facilityuser/", payload, &created); err != nil {
		return jellyfin.Account{}, fmt.Errorf("create the Kolibri account: %w", err)
	}
	if created.Username == "" {
		created.Username = username
	}
	return jellyfin.Account{UserID: created.ID, Username: created.Username}, nil
}

// DisableAccount soft-deletes the Kolibri learner account, preserving progress in case the person is re-added.
func (s *Service) DisableAccount(ctx context.Context, userID string) error {
	sess, err := s.openSession(ctx)
	if err != nil {
		return err
	}
	defer sess.close(ctx)
	err = sess.call(ctx, http.MethodDelete, "/api/auth/facilityuser/"+url.PathEscape(userID)+"/", nil, nil)
	if err != nil && !isStatus(err, http.StatusNotFound) {
		return fmt.Errorf("remove the Kolibri account: %w", err)
	}
	return nil
}

// SetPassword changes the Kolibri learner account's password.
func (s *Service) SetPassword(ctx context.Context, userID, password string) error {
	sess, err := s.openSession(ctx)
	if err != nil {
		return err
	}
	defer sess.close(ctx)
	err = sess.call(ctx, http.MethodPatch, "/api/auth/facilityuser/"+url.PathEscape(userID)+"/", map[string]any{
		"password": password,
	}, nil)
	if isStatus(err, http.StatusNotFound) {
		return problem.Conflict("account_missing", "That Kolibri account was deleted in Kolibri.")
	}
	if err != nil {
		return fmt.Errorf("set the Kolibri password: %w", err)
	}
	return nil
}
