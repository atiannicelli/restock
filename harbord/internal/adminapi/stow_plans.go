package adminapi

import (
	"context"
	"net/http"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/stowplan"
)

// Stow planner is the storage stow plan; *stowplan.Stow planner satisfies it.
type StowPlanner interface {
	Create(ctx context.Context, req model.StowPlanRequest, wait time.Duration) (*model.StowPlan, error)
	Get(ctx context.Context, id string, wait time.Duration) (*model.StowPlan, error)
	List(ctx context.Context, status string, limit int, cursor string) ([]model.StowPlan, *string, error)
	Update(ctx context.Context, id string, changes []model.StowPlanChange, wait time.Duration) (*model.StowPlan, error)
	AcceptSuggestion(ctx context.Context, stowPlanID, suggestionID string, wait time.Duration) (*model.StowPlan, error)
	Discard(ctx context.Context, id string) error
	Apply(ctx context.Context, id string, req model.ApplyStowPlanRequest, a stowplan.Applier) (*model.StowPlan, []model.Job, error)
	Storage(ctx context.Context) (*stowplan.StorageOverview, error)
	Trend(ctx context.Context, days int, dockID string) ([]stowplan.StorageTrendPoint, error)
}

var stowPlanStatuses = []string{model.StowPlanResolving, model.StowPlanReady, model.StowPlanFailed, model.StowPlanStale, model.StowPlanApplied,
	model.StowPlanDiscarded}

func (s *Server) stowPlanner() (StowPlanner, error) {
	if s.d.StowPlanner == nil {
		return nil, problem.Internal("The stow planner is not running.")
	}
	return s.d.StowPlanner, nil
}

func waitParam(r *http.Request) (time.Duration, error) {
	n, err := api.IntParam(r, "wait", 0, 0, 120)
	return time.Duration(n) * time.Second, err
}

func stowPlanID(r *http.Request) (string, error) {
	id := r.PathValue("stow_plan_id")
	if !ids.Valid(ids.StowPlan, id) {
		return "", problem.NotFound("No such stow plan.")
	}
	return id, nil
}

func (s *Server) listStowPlans(w http.ResponseWriter, r *http.Request) error {
	status, err := enumParam(r, "status", stowPlanStatuses)
	if err != nil {
		return err
	}
	pg, err := api.PagingParams(r, 50, 500)
	if err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	stowPlans, next, err := p.List(r.Context(), status, pg.Limit, pg.Cursor)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"stow_plans": nonNil(stowPlans), "next_cursor": next})
	return nil
}

func (s *Server) createStowPlan(w http.ResponseWriter, r *http.Request) error {
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	var req model.StowPlanRequest
	if err := api.Decode(r, &req, false); err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	stowPlan, err := p.Create(r.Context(), req, wait)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, stowPlan)
	return nil
}

func (s *Server) getStowPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := stowPlanID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	stowPlan, err := p.Get(r.Context(), id, wait)
	if err != nil {
		return notFound(err, "No such stow plan.")
	}
	api.OK(w, stowPlan)
	return nil
}

func (s *Server) updateStowPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := stowPlanID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	var body struct {
		Changes *[]model.StowPlanChange `json:"changes"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		return err
	}
	if body.Changes == nil {
		return problem.InvalidParams("changes is required.", problem.FieldError{Pointer: "/changes", Message: "required"})
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	stowPlan, err := p.Update(r.Context(), id, *body.Changes, wait)
	if err != nil {
		return notFound(err, "No such stow plan.")
	}
	api.OK(w, stowPlan)
	return nil
}

func (s *Server) discardStowPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := stowPlanID(r)
	if err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	if err := p.Discard(r.Context(), id); err != nil {
		return notFound(err, "No such stow plan.")
	}
	api.NoContent(w)
	return nil
}

func (s *Server) acceptSuggestion(w http.ResponseWriter, r *http.Request) error {
	id, err := stowPlanID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	stowPlan, err := p.AcceptSuggestion(r.Context(), id, r.PathValue("suggestion_id"), wait)
	if err != nil {
		return notFound(err, "No such stow plan or suggestion.")
	}
	api.OK(w, stowPlan)
	return nil
}

func (s *Server) applyStowPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := stowPlanID(r)
	if err != nil {
		return err
	}
	var req model.ApplyStowPlanRequest
	if err := api.Decode(r, &req, true); err != nil {
		return err
	}
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	pl, err := s.pipeline()
	if err != nil {
		return err
	}
	stowPlan, jobs, err := p.Apply(r.Context(), id, req, pl)
	if err != nil {
		return notFound(err, "No such stow plan.")
	}
	if s.d.Scheduler != nil {
		s.d.Scheduler.Nudge()
	}
	api.Accepted(w, map[string]any{"stow_plan": stowPlan, "jobs": nonNil(jobs)})
	return nil
}

func (s *Server) storage(w http.ResponseWriter, r *http.Request) error {
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	o, err := p.Storage(r.Context())
	if err != nil {
		return err
	}
	api.OK(w, o)
	return nil
}

func (s *Server) storageTrend(w http.ResponseWriter, r *http.Request) error {
	days, err := api.IntParam(r, "days", 90, 1, 90)
	if err != nil {
		return err
	}
	vol := r.URL.Query().Get("dock_id")
	p, err := s.stowPlanner()
	if err != nil {
		return err
	}
	pts, err := p.Trend(r.Context(), days, vol)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"points": nonNil(pts)})
	return nil
}
