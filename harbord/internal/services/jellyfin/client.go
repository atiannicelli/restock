package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// authHeader identifies harbord to Jellyfin. Jellyfin wants one even on calls that need no token.
const authHeader = `MediaBrowser Client="Snug Harbor", Device="harbord", DeviceId="harbord", Version="1"`

// apiError is a non-2xx answer from Jellyfin.
type apiError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("jellyfin: %s %s: %d", e.Method, e.Path, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// call sends one request to Jellyfin under /media. token is an API key or access token, or "" for the startup
// wizard and public endpoints. body is JSON-encoded unless nil; out, if not nil, receives the JSON answer.
func (s *Service) call(ctx context.Context, method, path string, q url.Values, token string, body, out any) error {
	u := s.base + basePath + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	auth := authHeader
	if token != "" {
		auth += `, Token="` + token + `"`
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &apiError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
		return fmt.Errorf("jellyfin: %s %s: decode: %w", method, path, err)
	}
	return nil
}

type publicInfo struct {
	Version                string `json:"Version"`
	ServerName             string `json:"ServerName"`
	ID                     string `json:"Id"`
	StartupWizardCompleted bool   `json:"StartupWizardCompleted"`
}

func (s *Service) publicInfo(ctx context.Context) (publicInfo, error) {
	var info publicInfo
	err := s.call(ctx, http.MethodGet, "/System/Info/Public", nil, "", nil, &info)
	return info, err
}

type user struct {
	ID     string         `json:"Id"`
	Name   string         `json:"Name"`
	Policy map[string]any `json:"Policy"`
}

func (u user) disabled() bool {
	v, _ := u.Policy["IsDisabled"].(bool)
	return v
}

func (s *Service) users(ctx context.Context, key string) ([]user, error) {
	var out []user
	err := s.call(ctx, http.MethodGet, "/Users", nil, key, nil, &out)
	return out, err
}

func findUser(us []user, name string) (user, bool) {
	for _, u := range us {
		if strings.EqualFold(u.Name, name) {
			return u, true
		}
	}
	return user{}, false
}

// setPolicy reads a user's policy, applies fn and writes the whole policy back, as Jellyfin requires.
func (s *Service) setPolicy(ctx context.Context, key, userID string, fn func(p map[string]any)) error {
	var u user
	if err := s.call(ctx, http.MethodGet, "/Users/"+url.PathEscape(userID), nil, key, nil, &u); err != nil {
		return err
	}
	if u.Policy == nil {
		u.Policy = map[string]any{}
	}
	fn(u.Policy)
	return s.call(ctx, http.MethodPost, "/Users/"+url.PathEscape(userID)+"/Policy", nil, key, u.Policy, nil)
}

func (s *Service) setPassword(ctx context.Context, key, userID, password string) error {
	body := map[string]any{"NewPw": password}
	if password == "" {
		body = map[string]any{"ResetPassword": true}
	}
	return s.call(ctx, http.MethodPost, "/Users/"+url.PathEscape(userID)+"/Password", nil, key, body, nil)
}

type virtualFolder struct {
	Name           string   `json:"Name"`
	CollectionType string   `json:"CollectionType"`
	Locations      []string `json:"Locations"`
	SupplyID       string   `json:"SupplyId"`
}

func (s *Service) virtualFolders(ctx context.Context, key string) ([]virtualFolder, error) {
	var out []virtualFolder
	err := s.call(ctx, http.MethodGet, "/Library/VirtualFolders", nil, key, nil, &out)
	return out, err
}

// itemCount returns how many items a library holds, or 0 if Jellyfin can't say.
func (s *Service) itemCount(ctx context.Context, key, parentID string) int {
	var out struct {
		TotalRecordCount int `json:"TotalRecordCount"`
	}
	q := url.Values{"ParentId": {parentID}, "Recursive": {"true"}, "Limit": {"0"},
		"IncludeItemTypes": {"Movie,Series,MusicAlbum,AudioBook,Book"}}
	if err := s.call(ctx, http.MethodGet, "/Items", q, key, nil, &out); err != nil {
		return 0
	}
	return out.TotalRecordCount
}
