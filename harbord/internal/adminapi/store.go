package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Pipeline runs resupply jobs; *pipeline.Pipeline satisfies it.
type Pipeline interface {
	UpdateEntry(ctx context.Context, storeID string, fn func(*model.StoreEntry) error) (*model.StoreEntry, error)
	Resupply(ctx context.Context, storeID string, force bool) (*model.Job, error)
	Verify(ctx context.Context, storeID string) (*model.Job, error)
	CancelJob(ctx context.Context, jobID string) (*model.Job, error)
	ApplyStowPlan(ctx context.Context, stowPlan *model.StowPlan) ([]model.Job, error)
	Queue() model.Queue
	Pause(ctx context.Context) (model.Queue, error)
	Resume(ctx context.Context) (model.Queue, error)
}

var (
	storeStates = []string{model.StorePending, model.StoreStowing, model.StoreReady, model.StoreUpdating,
		model.StoreFailed, model.StoreRemoving, model.StoreOffline}
	jobStates = []string{model.JobQueued, model.JobRunning, model.JobSucceeded, model.JobFailed, model.JobCancelled,
		model.JobSkipped}
)

func (s *Server) pipeline() (Pipeline, error) {
	if s.d.Pipeline == nil {
		return nil, problem.Internal("The resupply pipeline is not running.")
	}
	return s.d.Pipeline, nil
}

// notFound turns a store miss into a 404 problem.
func notFound(err error, detail string) error {
	if errors.Is(err, store.ErrNotFound) {
		return problem.NotFound(detail)
	}
	return err
}

// present fills fields that depend on the current time.
func (s *Server) present(e *model.StoreEntry) {
	e.Freshness = scheduler.Freshness(e, e.Schedule, time.Now())
	if e.Params == nil {
		e.Params = model.Params{}
	}
}

func (s *Server) storeEntry(ctx context.Context, id string) (*model.StoreEntry, error) {
	if !ids.Valid(ids.Stores, id) {
		return nil, problem.NotFound("No such store entry.")
	}
	var e model.StoreEntry
	if err := s.d.DB.Get(ctx, store.KindStore, id, &e); err != nil {
		return nil, notFound(err, "No such store entry.")
	}
	s.present(&e)
	return &e, nil
}

func enumParam(r *http.Request, name string, allowed []string) (string, error) {
	v := r.URL.Query().Get(name)
	if v != "" && !slices.Contains(allowed, v) {
		return "", problem.InvalidParams(name+" is not valid.", problem.FieldError{Pointer: name, Message: "must be one of " + strings.Join(allowed, ", ")})
	}
	return v, nil
}

func (s *Server) listStores(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	state, err := enumParam(r, "state", storeStates)
	if err != nil {
		return err
	}
	category := q.Get("category")
	if category != "" && !slices.ContainsFunc(manifest.Categories, func(c manifest.CategoryInfo) bool { return c.ID == category }) {
		return problem.InvalidParams("category is not valid.", problem.FieldError{Pointer: "category", Message: "unknown category"})
	}
	entries, err := store.List[model.StoreEntry](r.Context(), s.d.DB, store.KindStore, store.Query{})
	if err != nil {
		return err
	}
	out := []model.StoreEntry{}
	var total int64
	for _, e := range entries {
		if (q.Get("dock_id") != "" && e.DockID != q.Get("dock_id")) || (q.Get("supply_id") != "" && e.SupplyID != q.Get("supply_id")) ||
			(category != "" && e.Category != category) || (state != "" && e.State != state) {
			continue
		}
		s.present(&e)
		out = append(out, e)
		if e.Bytes != nil {
			total += *e.Bytes
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	api.OK(w, map[string]any{"entries": out, "totals": map[string]any{"count": len(out), "bytes": total}})
	return nil
}

func (s *Server) getStoreEntry(w http.ResponseWriter, r *http.Request) error {
	e, err := s.storeEntry(r.Context(), r.PathValue("store_id"))
	if err != nil {
		return err
	}
	api.OK(w, e)
	return nil
}

func (s *Server) patchStoreEntry(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if _, err := s.storeEntry(ctx, r.PathValue("store_id")); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := api.Decode(r, &raw, false); err != nil {
		return err
	}
	var fe []problem.FieldError
	var (
		schedule    *model.Schedule
		setSchedule bool
		paused      *bool
		label       *string
		setLabel    bool
	)
	for k, v := range raw {
		null := bytes.Equal(bytes.TrimSpace(v), []byte("null"))
		switch k {
		case "schedule":
			setSchedule = true
			if null {
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(v))
			dec.DisallowUnknownFields()
			var sc model.Schedule
			if err := dec.Decode(&sc); err != nil {
				fe = append(fe, problem.FieldError{Pointer: "/schedule", Message: "must be a schedule object"})
				continue
			}
			fe = append(fe, scheduler.Validate(sc, "/schedule")...)
			schedule = &sc
		case "paused":
			var b bool
			if null || json.Unmarshal(v, &b) != nil {
				fe = append(fe, problem.FieldError{Pointer: "/paused", Message: "must be a boolean"})
				continue
			}
			paused = &b
		case "label":
			setLabel = true
			if null {
				continue
			}
			var l string
			if json.Unmarshal(v, &l) != nil {
				fe = append(fe, problem.FieldError{Pointer: "/label", Message: "must be a string or null"})
				continue
			}
			if utf8.RuneCountInString(l) > 80 {
				fe = append(fe, problem.FieldError{Pointer: "/label", Message: "must be at most 80 characters"})
				continue
			}
			if l = strings.TrimSpace(l); l != "" {
				label = &l
			}
		default:
			fe = append(fe, problem.FieldError{Pointer: "/" + k, Message: "unknown field; variant, params and dock changes go through a stow plan"})
		}
	}
	if len(fe) > 0 {
		return problem.InvalidParams("The patch is not valid.", fe...)
	}
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	e, err := p.UpdateEntry(ctx, r.PathValue("store_id"), func(e *model.StoreEntry) error {
		if setSchedule {
			e.Internal.UserSchedule = schedule
		}
		if paused != nil {
			e.Schedule.Paused = *paused
		}
		if setLabel {
			e.Label = label
		}
		if s.d.Scheduler != nil {
			s.d.Scheduler.Refresh(e)
		}
		return nil
	})
	if err != nil {
		return notFound(err, "No such store entry.")
	}
	if s.d.Scheduler != nil {
		s.d.Scheduler.Nudge()
	}
	s.present(e)
	api.OK(w, e)
	return nil
}

func (s *Server) resupplyNow(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("store_id")
	if _, err := s.storeEntry(r.Context(), id); err != nil {
		return err
	}
	var body struct {
		Force bool `json:"force"`
	}
	if err := api.Decode(r, &body, true); err != nil {
		return err
	}
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	job, err := p.Resupply(r.Context(), id, body.Force)
	if err != nil {
		return notFound(err, "No such store entry.")
	}
	api.Accepted(w, job)
	return nil
}

func (s *Server) verifyStoreEntry(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("store_id")
	if _, err := s.storeEntry(r.Context(), id); err != nil {
		return err
	}
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	job, err := p.Verify(r.Context(), id)
	if err != nil {
		return notFound(err, "No such store entry.")
	}
	api.Accepted(w, job)
	return nil
}

func (s *Server) storeLogbook(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("store_id")
	if _, err := s.storeEntry(r.Context(), id); err != nil {
		return err
	}
	pg, err := api.PagingParams(r, 50, 500)
	if err != nil {
		return err
	}
	q := store.Query{Prefix: id + "/", Desc: true, Limit: pg.Limit}
	if pg.Cursor != "" {
		q.After = id + "/" + pg.Cursor
	}
	hist, next, err := store.Page(r.Context(), s.d.DB, store.KindLogbook, q, func(h model.LogbookEvent) string { return id + "/" + h.JobID })
	if err != nil {
		return err
	}
	if next != nil {
		c := strings.TrimPrefix(*next, id+"/")
		next = &c
	}
	api.OK(w, map[string]any{"logbook": nonNil(hist), "next_cursor": next})
	return nil
}

func (s *Server) schedule(w http.ResponseWriter, r *http.Request) error {
	days, err := api.IntParam(r, "days", 7, 1, 90)
	if err != nil {
		return err
	}
	if s.d.Scheduler == nil {
		return problem.Internal("The scheduler is not running.")
	}
	o, err := s.d.Scheduler.Upcoming(r.Context(), days)
	if err != nil {
		return err
	}
	api.OK(w, o)
	return nil
}

var supplyIDRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) error {
	pg, err := api.PagingParams(r, 50, 500)
	if err != nil {
		return err
	}
	var states []any
	for _, v := range r.URL.Query()["state"] {
		for _, st := range strings.Split(v, ",") {
			if !slices.Contains(jobStates, st) {
				return problem.InvalidParams("state is not valid.", problem.FieldError{Pointer: "state", Message: "must be one of " + strings.Join(jobStates, ", ")})
			}
			states = append(states, st)
		}
	}
	q := store.Query{Desc: true, Limit: pg.Limit, After: pg.Cursor}
	var where []string
	if len(states) > 0 {
		where = append(where, "json_extract(data, '$.state') IN (?"+strings.Repeat(",?", len(states)-1)+")")
		q.Args = append(q.Args, states...)
	}
	if sid := r.URL.Query().Get("store_id"); sid != "" {
		where = append(where, "json_extract(data, '$.store_id') = ?")
		q.Args = append(q.Args, sid)
	}
	if iid := r.URL.Query().Get("supply_id"); iid != "" {
		if len(iid) < 2 || len(iid) > 64 || !supplyIDRe.MatchString(iid) {
			return problem.InvalidParams("supply_id is not valid.", problem.FieldError{Pointer: "supply_id", Message: "must be a supply id"})
		}
		where = append(where, "json_extract(data, '$.supply_id') = ?")
		q.Args = append(q.Args, iid)
	}
	q.Where = strings.Join(where, " AND ")
	jobs, next, err := store.Page(r.Context(), s.d.DB, store.KindJob, q, func(j model.Job) string { return j.ID })
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"jobs": nonNil(jobs), "next_cursor": next})
	return nil
}

func (s *Server) job(ctx context.Context, id string) (*model.Job, error) {
	if !ids.Valid(ids.Job, id) {
		return nil, problem.NotFound("No such job.")
	}
	var j model.Job
	if err := s.d.DB.Get(ctx, store.KindJob, id, &j); err != nil {
		return nil, notFound(err, "No such job.")
	}
	return &j, nil
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) error {
	j, err := s.job(r.Context(), r.PathValue("job_id"))
	if err != nil {
		return err
	}
	api.OK(w, j)
	return nil
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("job_id")
	if _, err := s.job(r.Context(), id); err != nil {
		return err
	}
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	j, err := p.CancelJob(r.Context(), id)
	if err != nil {
		return notFound(err, "No such job.")
	}
	api.Accepted(w, j)
	return nil
}

func (s *Server) jobLog(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("job_id")
	if _, err := s.job(r.Context(), id); err != nil {
		return err
	}
	tail, err := api.IntParam(r, "tail", 200, 1, 10000)
	if err != nil {
		return err
	}
	lines, err := s.d.DB.TailLogs(r.Context(), store.KindJob, id, tail)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	for _, l := range lines {
		io.WriteString(w, l.At.UTC().Format(time.RFC3339)+" "+strings.ToUpper(l.Level)+" "+l.Message+"\n")
	}
	return nil
}

func (s *Server) getQueue(w http.ResponseWriter, r *http.Request) error {
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	api.OK(w, p.Queue())
	return nil
}

func (s *Server) pauseQueue(w http.ResponseWriter, r *http.Request) error {
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	q, err := p.Pause(r.Context())
	if err != nil {
		return err
	}
	api.OK(w, q)
	return nil
}

func (s *Server) resumeQueue(w http.ResponseWriter, r *http.Request) error {
	p, err := s.pipeline()
	if err != nil {
		return err
	}
	q, err := p.Resume(r.Context())
	if err != nil {
		return err
	}
	if s.d.Scheduler != nil {
		s.d.Scheduler.Nudge()
	}
	api.OK(w, q)
	return nil
}
