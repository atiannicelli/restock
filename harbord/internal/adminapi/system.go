package adminapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

func (s *Server) health(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, map[string]any{"status": "ok", "version": config.Version})
	return nil
}

type gatewayInfo struct {
	Port        int    `json:"port"`
	LoopbackURL string `json:"loopback_url"`
}

type systemInfo struct {
	Version          string       `json:"version"`
	Commit           string       `json:"commit,omitempty"`
	APIVersion       string       `json:"api_version"`
	StartedAt        time.Time    `json:"started_at"`
	Host             sysinfo.Host `json:"host"`
	Gateway          gatewayInfo  `json:"gateway"`
	CatalogVersion   *string      `json:"catalog_version"`
	SetupCompletedAt *time.Time   `json:"setup_completed_at"`
	StateDir         string       `json:"state_dir"`
}

func (s *Server) gatewayPort() int {
	if s.d.GatewayPort != nil {
		if p := s.d.GatewayPort(); p > 0 {
			return p
		}
	}
	return s.d.Config.GatewayPort
}

func (s *Server) system(w http.ResponseWriter, r *http.Request) error {
	port := s.gatewayPort()
	url := "http://127.0.0.1/"
	if port != 80 {
		url = "http://127.0.0.1:" + strconv.Itoa(port) + "/"
	}
	in := systemInfo{
		Version: config.Version, Commit: config.Commit, APIVersion: "1", StartedAt: s.d.StartedAt.UTC().Truncate(time.Second),
		Host: sysinfo.Get(), Gateway: gatewayInfo{Port: port, LoopbackURL: url}, StateDir: s.d.Config.StateDir,
	}
	if s.d.Catalog != nil {
		if v := s.d.Catalog.Store.Snapshot().Version(); v != "" {
			in.CatalogVersion = &v
		}
	}
	if s.d.Settings != nil {
		in.SetupCompletedAt = s.d.Settings.Get().SetupCompletedAt
	}
	api.OK(w, in)
	return nil
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) error {
	if s.d.Restart == nil {
		return problem.New(http.StatusConflict, "conflict", "This harbord cannot restart itself.")
	}
	w.WriteHeader(http.StatusAccepted)
	go func() {
		time.Sleep(200 * time.Millisecond)
		s.d.Restart()
	}()
	return nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, s.d.Settings.Get())
	return nil
}

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) error {
	var raw json.RawMessage
	if err := api.Decode(r, &raw, false); err != nil {
		return err
	}
	v, err := s.d.Settings.Patch(r.Context(), raw)
	if err != nil {
		return err
	}
	api.OK(w, v)
	return nil
}

func (s *Server) listVolumes(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, map[string]any{"volumes": s.d.Volumes.List()})
	return nil
}

func (s *Server) getVolume(w http.ResponseWriter, r *http.Request) error {
	v, ok := s.d.Volumes.Get(r.PathValue("volume_id"))
	if !ok {
		return problem.NotFound("No such volume.")
	}
	api.OK(w, v)
	return nil
}

func (s *Server) patchVolume(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("volume_id")
	if _, ok := s.d.Volumes.Get(id); !ok {
		return problem.NotFound("No such volume.")
	}
	var raw map[string]json.RawMessage
	if err := api.Decode(r, &raw, false); err != nil {
		return err
	}
	for k := range raw {
		if k != "primary" && k != "reserve_override_bytes" {
			return problem.InvalidParams("Unknown member " + k + ".")
		}
	}
	if b, ok := raw["reserve_override_bytes"]; ok {
		var v *int64
		if err := json.Unmarshal(b, &v); err != nil || (v != nil && *v < 0) {
			return problem.InvalidParams("reserve_override_bytes must be a non-negative integer or null.",
				problem.FieldError{Pointer: "/reserve_override_bytes", Message: "must be a non-negative integer or null"})
		}
		if _, err := s.d.Volumes.SetReserveOverride(r.Context(), id, v); err != nil {
			return err
		}
	}
	if b, ok := raw["primary"]; ok {
		var p bool
		if err := json.Unmarshal(b, &p); err != nil || !p {
			return problem.InvalidParams("primary can only be set to true.",
				problem.FieldError{Pointer: "/primary", Message: "must be true"})
		}
		if _, err := s.d.Volumes.SetPrimary(r.Context(), id); err != nil {
			return err
		}
	}
	v, _ := s.d.Volumes.Get(id)
	api.OK(w, v)
	return nil
}

func (s *Server) adoptVolume(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("volume_id")
	var body struct {
		Primary bool `json:"primary"`
	}
	if err := api.Decode(r, &body, true); err != nil {
		return err
	}
	man, v, err := s.d.Volumes.Adopt(r.Context(), id, body.Primary)
	if err != nil {
		return err
	}
	var imported, jobs any = []model.StockEntry{}, []model.Job{}
	if s.d.ImportVolume != nil {
		if imported, jobs, err = s.d.ImportVolume(r.Context(), id, man); err != nil {
			return err
		}
	}
	v, _ = s.d.Volumes.Get(id)
	api.OK(w, map[string]any{"volume": v, "imported": imported, "verify_jobs": jobs})
	return nil
}

func (s *Server) releaseVolume(w http.ResponseWriter, r *http.Request) error {
	v, err := s.d.Volumes.Release(r.Context(), r.PathValue("volume_id"))
	if err != nil {
		return err
	}
	api.OK(w, v)
	return nil
}
