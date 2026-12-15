package jellyfin

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

const (
	adminUser     = "harbor"
	householdName = "Household"
	appName       = "Snug Harbor"
)

// library is one of the Jellyfin libraries Snug Harbor creates, each on its own media folder.
type library struct {
	Name, Folder, CollectionType string
}

var libraries = []library{
	{"Movies", "Movies", "movies"},
	{"TV", "TV", "tvshows"},
	{"Music", "Music", "music"},
	{"Audiobooks", "Audiobooks", "books"},
}

// ensureSetup runs setup and records the outcome for GET /media. Run calls it every 30 seconds while Jellyfin runs;
// once Jellyfin is set up, a run only checks the API key and the libraries.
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
		s.log.Warn("jellyfin: setup", "err", err)
		s.alerts.Raise(ctx, AlertSetupFailed, alerts.Warning, "Media setup didn't finish",
			"Snug Harbor couldn't finish setting up Jellyfin: "+err.Error(), subj)
	case failedBefore:
		s.alerts.Resolve(ctx, AlertSetupFailed, subj)
	}
}

// setup completes Jellyfin's first-run wizard with an admin account Snug Harbor owns, gets an API key, applies the
// one-time server settings, points the libraries at the media folders and creates the Household account. Each step
// checks Jellyfin first, so setup can run again at any time.
func (s *Service) setup(ctx context.Context) error {
	media, ok := s.MediaDir()
	if !ok {
		return nil
	}
	info, err := s.publicInfo(ctx)
	if err != nil {
		return err
	}
	if !info.StartupWizardCompleted {
		if err := s.wizard(ctx); err != nil {
			return err
		}
	}
	key, err := s.apiKey(ctx)
	if err != nil {
		return err
	}
	st := s.state(ctx)
	if !st.Configured {
		if err := s.configure(ctx, key); err != nil {
			return err
		}
		if _, err := s.update(ctx, func(x *state) { x.Configured = true }); err != nil {
			return err
		}
	}
	if err := s.syncLibraries(ctx, key, media); err != nil {
		return err
	}
	if err := s.ensureHousehold(ctx, key); err != nil {
		return err
	}
	if st := s.state(ctx); st.SetupAt != nil {
		return nil
	}
	now := s.now().UTC()
	_, err = s.update(ctx, func(x *state) { x.SetupAt = &now })
	return err
}

func (s *Service) wizard(ctx context.Context) error {
	st, err := s.update(ctx, func(x *state) {
		if x.AdminPassword == "" {
			x.AdminUser, x.AdminPassword = adminUser, newPassword()
			x.APIKey = ""
		}
	})
	if err != nil {
		return err
	}
	steps := []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/Startup/Configuration", map[string]any{"UICulture": "en-US", "MetadataCountryCode": "US",
			"PreferredMetadataLanguage": "en", "ServerName": "Snug Harbor"}},
		{http.MethodGet, "/Startup/User", nil},
		{http.MethodPost, "/Startup/User", map[string]any{"Name": st.AdminUser, "Password": st.AdminPassword}},
		{http.MethodPost, "/Startup/RemoteAccess", map[string]any{"EnableRemoteAccess": true, "EnableAutomaticPortMapping": false}},
		{http.MethodPost, "/Startup/Complete", nil},
	}
	for _, st := range steps {
		var out any
		if st.method == http.MethodGet {
			out = &map[string]any{}
		}
		if err := s.call(ctx, st.method, st.path, nil, "", st.body, out); err != nil {
			return fmt.Errorf("first-run setup: %w", err)
		}
	}
	s.log.Info("jellyfin: completed the first-run setup")
	return nil
}

// apiKey returns harbord's API key, signing in as the admin to make one if there is none or it stopped working.
func (s *Service) apiKey(ctx context.Context) (string, error) {
	st := s.state(ctx)
	if st.APIKey != "" {
		err := s.call(ctx, http.MethodGet, "/System/Info", nil, st.APIKey, nil, &map[string]any{})
		if err == nil {
			return st.APIKey, nil
		}
		if c := statusOf(err); c != http.StatusUnauthorized && c != http.StatusForbidden {
			return "", err
		}
	}
	if st.AdminPassword == "" {
		return "", fmt.Errorf("jellyfin was set up outside Snug Harbor: sign in to it as an administrator to reconnect it")
	}
	var auth struct {
		AccessToken string `json:"AccessToken"`
	}
	if err := s.call(ctx, http.MethodPost, "/Users/AuthenticateByName", nil, "",
		map[string]any{"Username": st.AdminUser, "Pw": st.AdminPassword}, &auth); err != nil {
		return "", fmt.Errorf("sign in as %s: %w", st.AdminUser, err)
	}
	if err := s.call(ctx, http.MethodPost, "/Auth/Keys", url.Values{"app": {appName}}, auth.AccessToken, nil, nil); err != nil {
		return "", fmt.Errorf("create an API key: %w", err)
	}
	var keys struct {
		Items []struct {
			AccessToken string    `json:"AccessToken"`
			AppName     string    `json:"AppName"`
			DateCreated time.Time `json:"DateCreated"`
		} `json:"Items"`
	}
	if err := s.call(ctx, http.MethodGet, "/Auth/Keys", nil, auth.AccessToken, nil, &keys); err != nil {
		return "", err
	}
	key := ""
	var newest time.Time
	for _, k := range keys.Items {
		if k.AppName == appName && (key == "" || !k.DateCreated.Before(newest)) {
			key, newest = k.AccessToken, k.DateCreated
		}
	}
	if key == "" {
		return "", fmt.Errorf("jellyfin didn't list the new API key")
	}
	if _, err := s.update(ctx, func(x *state) { x.APIKey = key }); err != nil {
		return "", err
	}
	return key, nil
}

// configure turns off Jellyfin's plugin repository and plugin auto-updates, since Snug Harbor decides what changes on
// the server, and turns on hardware transcoding with VideoToolbox.
func (s *Service) configure(ctx context.Context, key string) error {
	var cfg map[string]any
	if err := s.call(ctx, http.MethodGet, "/System/Configuration", nil, key, nil, &cfg); err != nil {
		return err
	}
	cfg["PluginRepositories"] = []any{}
	if err := s.call(ctx, http.MethodPost, "/System/Configuration", nil, key, cfg, nil); err != nil {
		return fmt.Errorf("turn off the plugin repository: %w", err)
	}
	var tasks []struct {
		ID  string `json:"Id"`
		Key string `json:"Key"`
	}
	if err := s.call(ctx, http.MethodGet, "/ScheduledTasks", nil, key, nil, &tasks); err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Key == "PluginUpdates" {
			if err := s.call(ctx, http.MethodPost, "/ScheduledTasks/"+url.PathEscape(t.ID)+"/Triggers", nil, key, []any{}, nil); err != nil {
				return fmt.Errorf("turn off plugin updates: %w", err)
			}
		}
	}
	var enc map[string]any
	if err := s.call(ctx, http.MethodGet, "/System/Configuration/encoding", nil, key, nil, &enc); err != nil {
		return err
	}
	enc["HardwareAccelerationType"] = "videotoolbox"
	if err := s.call(ctx, http.MethodPost, "/System/Configuration/encoding", nil, key, enc, nil); err != nil {
		return fmt.Errorf("turn on hardware transcoding: %w", err)
	}
	return nil
}

// syncLibraries creates the Snug Harbor libraries and keeps them pointed at the media folders on the current media
// drive. Libraries the admin deleted stay deleted, and folders the admin added to a library stay.
func (s *Service) syncLibraries(ctx context.Context, key, media string) error {
	have, err := s.virtualFolders(ctx, key)
	if err != nil {
		return err
	}
	st := s.state(ctx)
	for _, lib := range libraries {
		want := filepath.Join(media, lib.Folder)
		last, created := st.Libraries[lib.Name]
		i := slices.IndexFunc(have, func(f virtualFolder) bool { return strings.EqualFold(f.Name, lib.Name) })
		switch {
		case i < 0 && created:
			continue
		case i < 0:
			q := url.Values{"name": {lib.Name}, "collectionType": {lib.CollectionType}, "paths": {want}, "refreshLibrary": {"true"}}
			body := map[string]any{"LibraryOptions": map[string]any{"EnableRealtimeMonitor": true}}
			if err := s.call(ctx, http.MethodPost, "/Library/VirtualFolders", q, key, body, nil); err != nil {
				return fmt.Errorf("create the %s library: %w", lib.Name, err)
			}
		case !slices.Contains(have[i].Locations, want):
			body := map[string]any{"Name": have[i].Name, "PathInfo": map[string]any{"Path": want}}
			if err := s.call(ctx, http.MethodPost, "/Library/VirtualFolders/Paths", url.Values{"refreshLibrary": {"true"}}, key, body, nil); err != nil {
				return fmt.Errorf("point the %s library at %s: %w", lib.Name, want, err)
			}
			if last != "" && last != want && slices.Contains(have[i].Locations, last) {
				q := url.Values{"name": {have[i].Name}, "path": {last}, "refreshLibrary": {"false"}}
				if err := s.call(ctx, http.MethodDelete, "/Library/VirtualFolders/Paths", q, key, nil, nil); err != nil {
					s.log.Warn("jellyfin: remove the old library folder", "library", lib.Name, "path", last, "err", err)
				}
			}
		case last == want:
			continue
		}
		if _, err := s.update(ctx, func(x *state) {
			if x.Libraries == nil {
				x.Libraries = map[string]string{}
			}
			x.Libraries[lib.Name] = want
		}); err != nil {
			return err
		}
	}
	return nil
}

// ensureHousehold creates the shared Household account: no password, shown on Jellyfin's sign-in screen, and unable
// to delete media or change its own settings.
func (s *Service) ensureHousehold(ctx context.Context, key string) error {
	st := s.state(ctx)
	if st.HouseholdID != "" {
		return nil
	}
	us, err := s.users(ctx, key)
	if err != nil {
		return err
	}
	u, ok := findUser(us, householdName)
	if !ok {
		if err := s.call(ctx, http.MethodPost, "/Users/New", nil, key, map[string]any{"Name": householdName}, &u); err != nil {
			return fmt.Errorf("create the Household account: %w", err)
		}
	}
	if err := s.setPolicy(ctx, key, u.ID, func(p map[string]any) {
		p["IsHidden"] = false
		p["IsDisabled"] = false
		p["IsAdministrator"] = false
		p["EnableUserPreferenceAccess"] = false
		p["EnableContentDeletion"] = false
		p["EnablePublicSharing"] = false
	}); err != nil {
		return fmt.Errorf("set the Household account's permissions: %w", err)
	}
	if err := s.setPassword(ctx, key, u.ID, ""); err != nil {
		return fmt.Errorf("clear the Household account's password: %w", err)
	}
	_, err = s.update(ctx, func(x *state) { x.HouseholdID = u.ID })
	return err
}

// passwordAlphabet leaves out letters and digits that are easy to confuse.
const passwordAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// newPassword returns a random password in three groups of four, e.g. "k7mq-x2pa-9fhe" (about 59 bits).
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

// writeNetworkXML writes Jellyfin's network settings before it starts: the /media base URL, loopback only, no
// discovery or port mapping, and the gateway as a trusted proxy so Jellyfin sees each client's own address.
func writeNetworkXML(path string, port int) error {
	p := strconv.Itoa(port)
	body := `<?xml version="1.0" encoding="utf-8"?>
<NetworkConfiguration xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
  <BaseUrl>` + basePath + `</BaseUrl>
  <EnableHttps>false</EnableHttps>
  <InternalHttpPort>` + p + `</InternalHttpPort>
  <PublicHttpPort>` + p + `</PublicHttpPort>
  <AutoDiscovery>false</AutoDiscovery>
  <EnableUPnP>false</EnableUPnP>
  <EnableIPv4>true</EnableIPv4>
  <EnableIPv6>false</EnableIPv6>
  <EnableRemoteAccess>true</EnableRemoteAccess>
  <LocalNetworkAddresses>
    <string>127.0.0.1</string>
  </LocalNetworkAddresses>
  <KnownProxies>
    <string>127.0.0.1</string>
  </KnownProxies>
  <IgnoreVirtualInterfaces>true</IgnoreVirtualInterfaces>
</NetworkConfiguration>
`
	if b, err := os.ReadFile(path); err == nil && string(b) == body {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
