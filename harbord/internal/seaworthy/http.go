package seaworthy

import (
	"errors"
	"net/http"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Mount adds the admin seaworthiness operations to mux under prefix (for example "/v1").
func (r *Runner) Mount(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/seaworthy", r.handleOverview)
	mux.HandleFunc("POST "+prefix+"/seaworthy/run", r.handleRun)
	mux.HandleFunc("GET "+prefix+"/seaworthy/runs", r.handleList)
	mux.HandleFunc("GET "+prefix+"/seaworthy/runs/{run_id}", r.handleGet)
	mux.HandleFunc("POST "+prefix+"/seaworthy/runs/{run_id}/continue", r.handleContinue)
	mux.HandleFunc("POST "+prefix+"/seaworthy/runs/{run_id}/cancel", r.handleCancel)
}

func (r *Runner) handleOverview(w http.ResponseWriter, req *http.Request) {
	o, err := r.Overview(req.Context())
	if err != nil {
		api.Error(w, req, err)
		return
	}
	api.OK(w, o)
}

func (r *Runner) handleRun(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Level string `json:"level"`
	}
	if err := api.Decode(req, &body, false); err != nil {
		api.Error(w, req, err)
		return
	}
	run, err := r.Start(body.Level)
	if err != nil {
		api.Error(w, req, err)
		return
	}
	api.Accepted(w, run)
}

func (r *Runner) handleList(w http.ResponseWriter, req *http.Request) {
	pg, err := api.PagingParams(req, 50, 500)
	if err != nil {
		api.Error(w, req, err)
		return
	}
	level := req.URL.Query().Get("level")
	switch level {
	case "", Quick, Full, OfflineDrill:
	default:
		api.Error(w, req, problem.InvalidParams("level is not valid.", problem.FieldError{Pointer: "level", Message: "must be quick, full or offline_drill"}))
		return
	}
	runs, next, err := r.List(req.Context(), level, pg.Limit, pg.Cursor)
	if err != nil {
		api.Error(w, req, err)
		return
	}
	api.OK(w, map[string]any{"runs": runs, "next_cursor": next})
}

func runID(w http.ResponseWriter, req *http.Request) (string, bool) {
	id := req.PathValue("run_id")
	if !ids.Valid(ids.Seaworthy, id) {
		api.Error(w, req, problem.NotFound("No such seaworthiness run."))
		return "", false
	}
	return id, true
}

func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return problem.NotFound("No such seaworthiness run.")
	}
	return err
}

func (r *Runner) handleGet(w http.ResponseWriter, req *http.Request) {
	id, ok := runID(w, req)
	if !ok {
		return
	}
	run, err := r.Get(req.Context(), id)
	if err != nil {
		api.Error(w, req, notFound(err))
		return
	}
	api.OK(w, run)
}

func (r *Runner) handleContinue(w http.ResponseWriter, req *http.Request) {
	id, ok := runID(w, req)
	if !ok {
		return
	}
	run, err := r.Continue(req.Context(), id)
	if err != nil {
		api.Error(w, req, notFound(err))
		return
	}
	api.Accepted(w, run)
}

func (r *Runner) handleCancel(w http.ResponseWriter, req *http.Request) {
	id, ok := runID(w, req)
	if !ok {
		return
	}
	run, err := r.Cancel(req.Context(), id)
	if err != nil {
		api.Error(w, req, notFound(err))
		return
	}
	api.Accepted(w, run)
}
