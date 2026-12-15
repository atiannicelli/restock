package adminapi

import (
	"context"
	"net/http"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Planner is the storage pre-flight; *preflight.Planner satisfies it.
type Planner interface {
	Create(ctx context.Context, req model.PlanRequest, wait time.Duration) (*model.Plan, error)
	Get(ctx context.Context, id string, wait time.Duration) (*model.Plan, error)
	List(ctx context.Context, status string, limit int, cursor string) ([]model.Plan, *string, error)
	Update(ctx context.Context, id string, changes []model.PlanChange, wait time.Duration) (*model.Plan, error)
	AcceptSuggestion(ctx context.Context, planID, suggestionID string, wait time.Duration) (*model.Plan, error)
	Discard(ctx context.Context, id string) error
	Apply(ctx context.Context, id string, req model.ApplyPlanRequest, a preflight.Applier) (*model.Plan, []model.Job, error)
	Storage(ctx context.Context) (*preflight.StorageOverview, error)
	Trend(ctx context.Context, days int, volumeID string) ([]preflight.StorageTrendPoint, error)
}

var planStatuses = []string{model.PlanResolving, model.PlanReady, model.PlanFailed, model.PlanStale, model.PlanApplied,
	model.PlanDiscarded}

func (s *Server) planner() (Planner, error) {
	if s.d.Planner == nil {
		return nil, problem.Internal("The planner is not running.")
	}
	return s.d.Planner, nil
}

func waitParam(r *http.Request) (time.Duration, error) {
	n, err := api.IntParam(r, "wait", 0, 0, 120)
	return time.Duration(n) * time.Second, err
}

func planID(r *http.Request) (string, error) {
	id := r.PathValue("plan_id")
	if !ids.Valid(ids.Plan, id) {
		return "", problem.NotFound("No such plan.")
	}
	return id, nil
}

func (s *Server) listPlans(w http.ResponseWriter, r *http.Request) error {
	status, err := enumParam(r, "status", planStatuses)
	if err != nil {
		return err
	}
	pg, err := api.PagingParams(r, 50, 500)
	if err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	plans, next, err := p.List(r.Context(), status, pg.Limit, pg.Cursor)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"plans": nonNil(plans), "next_cursor": next})
	return nil
}

func (s *Server) createPlan(w http.ResponseWriter, r *http.Request) error {
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	var req model.PlanRequest
	if err := api.Decode(r, &req, false); err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	plan, err := p.Create(r.Context(), req, wait)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, plan)
	return nil
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := planID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	plan, err := p.Get(r.Context(), id, wait)
	if err != nil {
		return notFound(err, "No such plan.")
	}
	api.OK(w, plan)
	return nil
}

func (s *Server) updatePlan(w http.ResponseWriter, r *http.Request) error {
	id, err := planID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	var body struct {
		Changes *[]model.PlanChange `json:"changes"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		return err
	}
	if body.Changes == nil {
		return problem.InvalidParams("changes is required.", problem.FieldError{Pointer: "/changes", Message: "required"})
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	plan, err := p.Update(r.Context(), id, *body.Changes, wait)
	if err != nil {
		return notFound(err, "No such plan.")
	}
	api.OK(w, plan)
	return nil
}

func (s *Server) discardPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := planID(r)
	if err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	if err := p.Discard(r.Context(), id); err != nil {
		return notFound(err, "No such plan.")
	}
	api.NoContent(w)
	return nil
}

func (s *Server) acceptSuggestion(w http.ResponseWriter, r *http.Request) error {
	id, err := planID(r)
	if err != nil {
		return err
	}
	wait, err := waitParam(r)
	if err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	plan, err := p.AcceptSuggestion(r.Context(), id, r.PathValue("suggestion_id"), wait)
	if err != nil {
		return notFound(err, "No such plan or suggestion.")
	}
	api.OK(w, plan)
	return nil
}

func (s *Server) applyPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := planID(r)
	if err != nil {
		return err
	}
	var req model.ApplyPlanRequest
	if err := api.Decode(r, &req, true); err != nil {
		return err
	}
	p, err := s.planner()
	if err != nil {
		return err
	}
	pl, err := s.pipeline()
	if err != nil {
		return err
	}
	plan, jobs, err := p.Apply(r.Context(), id, req, pl)
	if err != nil {
		return notFound(err, "No such plan.")
	}
	if s.d.Scheduler != nil {
		s.d.Scheduler.Nudge()
	}
	api.Accepted(w, map[string]any{"plan": plan, "jobs": nonNil(jobs)})
	return nil
}

func (s *Server) storage(w http.ResponseWriter, r *http.Request) error {
	p, err := s.planner()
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
	vol := r.URL.Query().Get("volume_id")
	p, err := s.planner()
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
