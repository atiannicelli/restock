package jellyfin

import (
	"context"
	"net/http"
	"net/url"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// MountAdmin registers the admin media routes under prefix, for example "/v1".
func (s *Service) MountAdmin(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/media", s.adminStatus)
	mux.HandleFunc("GET "+prefix+"/media/admin", s.adminAccount)
	mux.HandleFunc("GET "+prefix+"/media/people", s.adminPeople)
	mux.HandleFunc("POST "+prefix+"/media/people", s.adminAddPerson)
	mux.HandleFunc("DELETE "+prefix+"/media/people/{person_id}", s.adminRemovePerson)
	mux.HandleFunc("POST "+prefix+"/media/people/{person_id}/password", s.adminResetPassword)
	mux.HandleFunc("POST "+prefix+"/media/upgrade/approve", s.adminApprove)
	mux.HandleFunc("POST "+prefix+"/media/rollback", s.adminRollback)
}

func (s *Service) adminStatus(w http.ResponseWriter, r *http.Request) {
	api.OK(w, s.Status(r.Context()))
}

func (s *Service) adminAccount(w http.ResponseWriter, r *http.Request) {
	user, password, ok := s.AdminCredentials(r.Context())
	if !ok {
		api.Error(w, r, problem.New(http.StatusServiceUnavailable, "media_not_ready", "Jellyfin is still being set up."))
		return
	}
	api.OK(w, map[string]string{"username": user, "password": password})
}

func (s *Service) adminPeople(w http.ResponseWriter, r *http.Request) {
	people, err := s.People(r.Context())
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, map[string]any{"people": people})
}

// credentials is a person with the password of their new or reset account, shown once.
type credentials struct {
	Person   Person `json:"person"`
	Password string `json:"password"`
}

func (s *Service) adminAddPerson(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		api.Error(w, r, err)
		return
	}
	p, pw, err := s.AddPerson(r.Context(), body.Name)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.JSON(w, http.StatusCreated, credentials{Person: p, Password: pw})
}

func (s *Service) adminRemovePerson(w http.ResponseWriter, r *http.Request) {
	if err := s.RemovePerson(r.Context(), r.PathValue("person_id")); err != nil {
		api.Error(w, r, err)
		return
	}
	api.NoContent(w)
}

func (s *Service) adminResetPassword(w http.ResponseWriter, r *http.Request) {
	p, pw, err := s.ResetPassword(r.Context(), r.PathValue("person_id"))
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, credentials{Person: p, Password: pw})
}

func (s *Service) adminApprove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version string `json:"version"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		api.Error(w, r, err)
		return
	}
	if body.Version == "" {
		api.Error(w, r, problem.InvalidParams("version is required",
			problem.FieldError{Pointer: "/version", Message: "required"}))
		return
	}
	if err := s.ApproveUpgrade(r.Context(), body.Version); err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, s.Status(r.Context()))
}

func (s *Service) adminRollback(w http.ResponseWriter, r *http.Request) {
	if err := s.Rollback(r.Context()); err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, s.Status(r.Context()))
}

// PortalLibrary is a Jellyfin library in the portal's Media section (portal MediaLibrary).
type PortalLibrary struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	ItemCount int    `json:"item_count"`
	URL       string `json:"url"`
}

// portalKind maps a Jellyfin collection type to the portal's library kinds.
func portalKind(collectionType string) string {
	switch collectionType {
	case "movies", "tvshows", "homevideos", "musicvideos":
		return "videos"
	case "music":
		return "music"
	case "books":
		return "books"
	case "photos":
		return "photos"
	}
	return "mixed"
}

// libraryURL links to a library's page in Jellyfin's web app, the way Jellyfin's own web app does.
func libraryURL(id, collectionType string) string {
	page := map[string]string{"movies": "movies", "tvshows": "tv", "music": "music", "books": "books",
		"musicvideos": "musicvideos"}[collectionType]
	if page == "" {
		return basePath + "/web/#/list?parentId=" + url.QueryEscape(id)
	}
	return basePath + "/web/#/" + page + "?topParentId=" + url.QueryEscape(id) + "&collectionType=" + collectionType
}

// MountPortal registers the portal GET /media route under prefix, for example "/api/v1". section reports whether
// the portal's media section can serve, and why not.
func (s *Service) MountPortal(mux *http.ServeMux, prefix string, section func(ctx context.Context) (bool, string, error),
	unavailable func(section, reason string) error) {
	mux.HandleFunc("GET "+prefix+"/media", func(w http.ResponseWriter, r *http.Request) {
		ok, reason, err := section(r.Context())
		if err != nil {
			api.Error(w, r, err)
			return
		}
		if !ok {
			api.Error(w, r, unavailable("media", reason))
			return
		}
		libs := []PortalLibrary{}
		for _, l := range s.Libraries(r.Context()) {
			libs = append(libs, PortalLibrary{ID: l.ID, Title: l.Name, Kind: portalKind(l.Kind), ItemCount: l.ItemCount,
				URL: libraryURL(l.ID, l.Kind)})
		}
		api.OK(w, map[string]any{"libraries": libs, "web_url": basePath + "/web/", "server_urls": s.ServerURLs()})
	})
}

// SectionState is the portal's media section hook: available while Jellyfin runs.
func (s *Service) SectionState(context.Context, []model.StockEntry) (bool, string) {
	if s.Running() {
		return true, ""
	}
	s.mu.Lock()
	ff := s.ffmpeg
	s.mu.Unlock()
	if ff == nil {
		return false, "not_stocked"
	}
	return false, "service_down"
}
