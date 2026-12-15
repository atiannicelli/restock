// Package problem writes RFC 9457 problem details with the urn:snug-harbor:problem:<code> type both APIs use.
package problem

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// Error is an API error. Handlers return it, and Write turns it into application/problem+json.
type Error struct {
	Status int
	Code   string
	Title  string
	Detail string
	// Errors lists field errors for invalid_params.
	Errors []FieldError
	// Extra holds additional members, such as job_id, run_id, section or reason.
	Extra map[string]any
	// RetryAfter, when set, is sent as the Retry-After header in seconds.
	RetryAfter int
}

type FieldError struct {
	Pointer string `json:"pointer"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

// With returns a copy of e with an extra member set.
func (e *Error) With(key string, v any) *Error {
	c := *e
	c.Extra = map[string]any{}
	for k, val := range e.Extra {
		c.Extra[k] = val
	}
	c.Extra[key] = v
	return &c
}

var titles = map[string]string{
	"bad_request":              "Bad request",
	"forbidden":                "Forbidden",
	"not_found":                "Not found",
	"invalid_params":           "Invalid parameters",
	"item_not_available":       "Item not available",
	"acknowledgement_required": "Acknowledgement required",
	"stow_plan_not_ready":      "Stow plan not ready",
	"stow_plan_blocked":        "Stow plan blocked",
	"stow_plan_stale":          "Stow plan stale",
	"job_already_running":      "Job already running",
	"job_finished":             "Job finished",
	"dock_not_prepared":        "Dock not prepared",
	"dock_in_use":              "Dock in use",
	"dock_offline":             "Dock offline",
	"cargo_in_use":             "Item in use",
	"service_not_controllable": "Service not controllable",
	"seaworthy_running":        "Seaworthiness check running",
	"seaworthy_not_waiting":    "Seaworthiness run not waiting",
	"seaworthy_finished":       "Seaworthiness run finished",
	"embedding_model_missing":  "Embedding model missing",
	"network_unknown":          "Network unknown",
	"file_too_large":           "File too large",
	"unsupported_media_type":   "Unsupported media type",
	"internal":                 "Internal error",
	"not_implemented":          "Not implemented",
	"source_unreachable":       "Source unreachable",
	"offline":                  "Offline",
	"client_required":          "Client cookie required",
	"cross_origin":             "Cross-origin request refused",
	"rate_limited":             "Too many requests",
	"section_unavailable":      "Section unavailable",
	"uploads_disabled":         "Uploads disabled",
	"session_busy":             "Session busy",
	"document_limit":           "Document limit reached",
	"queue_full":               "Queue full",
	"method_not_allowed":       "Method not allowed",
	"media_not_ready":          "Media server not ready",
	"media_not_stowed":         "Media server not stowed",
	"media_rolled_back":        "Media server rolled back",
	"media_no_backup":          "No media server backup",
	"media_no_upgrade":         "No media server upgrade waiting",
	"person_exists":            "Person exists",
	"account_exists":           "Account exists",
	"account_missing":          "Account missing",
}

// New makes an Error.
func New(status int, code, detail string) *Error {
	return &Error{Status: status, Code: code, Detail: detail}
}

func Newf(status int, code, format string, a ...any) *Error {
	return New(status, code, fmt.Sprintf(format, a...))
}

func BadRequest(detail string) *Error { return New(http.StatusBadRequest, "bad_request", detail) }
func NotFound(detail string) *Error   { return New(http.StatusNotFound, "not_found", detail) }
func Internal(detail string) *Error   { return New(http.StatusInternalServerError, "internal", detail) }
func NotImplemented() *Error {
	return New(http.StatusNotImplemented, "not_implemented", "This operation belongs to a later phase.")
}
func Forbidden(detail string) *Error { return New(http.StatusForbidden, "forbidden", detail) }
func Offline(detail string) *Error   { return New(http.StatusServiceUnavailable, "offline", detail) }
func Unreachable(detail string) *Error {
	return New(http.StatusBadGateway, "source_unreachable", detail)
}
func Conflict(code, detail string) *Error { return New(http.StatusConflict, code, detail) }

// InvalidParams makes a 422 invalid_params error with field errors.
func InvalidParams(detail string, errs ...FieldError) *Error {
	e := New(http.StatusUnprocessableEntity, "invalid_params", detail)
	e.Errors = errs
	return e
}

// From converts any error to an *Error, wrapping unknown errors as internal.
func From(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return Internal(err.Error())
}

// Body returns the problem document for e.
func (e *Error) Body() map[string]any {
	title := e.Title
	if title == "" {
		title = titles[e.Code]
		if title == "" {
			title = http.StatusText(e.Status)
		}
	}
	body := map[string]any{
		"type":   "urn:snug-harbor:problem:" + e.Code,
		"title":  title,
		"status": e.Status,
		"code":   e.Code,
	}
	if e.Detail != "" {
		body["detail"] = e.Detail
	}
	if len(e.Errors) > 0 {
		body["errors"] = e.Errors
	}
	for k, v := range e.Extra {
		body[k] = v
	}
	return body
}

// Write sends err as application/problem+json.
func Write(w http.ResponseWriter, r *http.Request, err error) {
	e := From(err)
	body := e.Body()
	if r != nil {
		body["instance"] = r.URL.Path
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(body)
}
