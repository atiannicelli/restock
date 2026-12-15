// Package api has small helpers shared by the admin and portal HTTP handlers.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// JSON writes v with status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	if v != nil && status != http.StatusNoContent {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// OK writes v with 200.
func OK(w http.ResponseWriter, v any) { JSON(w, http.StatusOK, v) }

// Accepted writes v with 202.
func Accepted(w http.ResponseWriter, v any) { JSON(w, http.StatusAccepted, v) }

// NoContent writes 204.
func NoContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// Error writes err as a problem document.
func Error(w http.ResponseWriter, r *http.Request, err error) { problem.Write(w, r, err) }

// MaxBody is the default request body limit for JSON bodies.
const MaxBody = 1 << 20

// Decode reads a JSON request body into v. Unknown fields are rejected so typos surface as invalid_params.
// An empty body leaves v unchanged when allowEmpty is set.
func Decode(r *http.Request, v any, allowEmpty bool) error {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") &&
		!strings.HasPrefix(ct, "application/merge-patch+json") {
		return problem.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "expected application/json")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) && allowEmpty {
			return nil
		}
		if errors.Is(err, io.EOF) {
			return problem.InvalidParams("request body is required")
		}
		return problem.InvalidParams("invalid JSON body: " + err.Error())
	}
	return nil
}

// Paging is the limit and cursor query parameters.
type Paging struct {
	Limit  int
	Cursor string
}

// PagingParams reads limit (1..max, default def) and cursor.
func PagingParams(r *http.Request, def, max int) (Paging, error) {
	p := Paging{Limit: def, Cursor: r.URL.Query().Get("cursor")}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > max {
			return p, problem.InvalidParams("limit out of range", problem.FieldError{Pointer: "limit", Message: "must be 1.." + strconv.Itoa(max)})
		}
		p.Limit = n
	}
	return p, nil
}

// IntParam reads an optional integer query parameter within [min, max].
func IntParam(r *http.Request, name string, def, min, max int) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, problem.InvalidParams(name+" out of range", problem.FieldError{Pointer: name, Message: "must be " + strconv.Itoa(min) + ".." + strconv.Itoa(max)})
	}
	return n, nil
}

// FloatParam reads an optional float query parameter within [min, max]. ok is false when absent.
func FloatParam(r *http.Request, name string, min, max float64) (v float64, ok bool, err error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return 0, false, nil
	}
	v, err = strconv.ParseFloat(s, 64)
	if err != nil || v < min || v > max {
		return 0, false, problem.InvalidParams(name+" out of range", problem.FieldError{Pointer: name, Message: "invalid number"})
	}
	return v, true, nil
}

// BoolParam reads an optional boolean query parameter.
func BoolParam(r *http.Request, name string, def bool) (bool, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(s)
	if err != nil {
		return false, problem.InvalidParams(name+" must be true or false", problem.FieldError{Pointer: name, Message: "invalid boolean"})
	}
	return v, nil
}
