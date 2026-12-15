// Package model holds the admin API's resource types, shared by the store, stow planner, scheduler, pipeline and API.
// JSON field names and enums follow api/admin.openapi.yaml exactly.
package model

import (
	"encoding/json"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Problem is a stored RFC 9457 problem document.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code"`
}

// ProblemFrom converts an error to a Problem. It returns nil for a nil error.
func ProblemFrom(err error) *Problem {
	if err == nil {
		return nil
	}
	b := problem.From(err).Body()
	p := &Problem{Code: b["code"].(string), Type: b["type"].(string), Title: b["title"].(string), Status: b["status"].(int)}
	if d, ok := b["detail"].(string); ok {
		p.Detail = d
	}
	return p
}

type TimeWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Schedule is catalog/schema.json#/$defs/catalogSchedule.
type Schedule struct {
	Kind       string      `json:"kind"`
	CheckEvery string      `json:"check_every,omitempty"`
	Every      string      `json:"every,omitempty"`
	Window     *TimeWindow `json:"window,omitempty"`
}

type EffectiveSchedule struct {
	Kind       string      `json:"kind"`
	CheckEvery string      `json:"check_every,omitempty"`
	Every      string      `json:"every,omitempty"`
	Window     *TimeWindow `json:"window"`
	Source     string      `json:"source"` // manifest | user
	Paused     bool        `json:"paused"`
}

// Region is a region parameter value.
type Region struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	BBox     [4]float64      `json:"bbox"`
	Geometry json.RawMessage `json:"geometry,omitempty"`
}

// Params are the user-supplied item parameters.
type Params map[string]any

// Region returns the region parameter, if any.
func (p Params) Region() (*Region, bool) {
	v, ok := p["region"]
	if !ok || v == nil {
		return nil, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var r Region
	if json.Unmarshal(b, &r) != nil {
		return nil, false
	}
	return &r, true
}

// Store entry states.
const (
	StorePending  = "pending"
	StoreStowing  = "stowing"
	StoreReady    = "ready"
	StoreUpdating = "updating"
	StoreFailed   = "failed"
	StoreRemoving = "removing"
	StoreOffline  = "offline"
)

// StoreEntry is a stowed item. Internal is persisted but never sent over the API.
type StoreEntry struct {
	ID               string            `json:"id"`
	SupplyID         string            `json:"supply_id"`
	Title            string            `json:"title"`
	Label            *string           `json:"label"`
	Category         string            `json:"category"`
	Variant          string            `json:"variant"`
	Params           Params            `json:"params"`
	DockID           string            `json:"dock_id"`
	Schedule         EffectiveSchedule `json:"schedule"`
	State            string            `json:"state"`
	Version          *string           `json:"version"`
	Bytes            *int64            `json:"bytes"`
	Freshness        string            `json:"freshness"`
	LastCheckedAt    *time.Time        `json:"last_checked_at"`
	NextCheckAt      *time.Time        `json:"next_check_at"`
	LastResuppliedAt *time.Time        `json:"last_resupplied_at"`
	LastResult       *string           `json:"last_result"`
	LastError        *Problem          `json:"last_error"`
	CurrentJobID     *string           `json:"current_job_id"`
	WaitingReason    *string           `json:"waiting_reason"`
	Retired          bool              `json:"retired"`
	Served           bool              `json:"served"`
	LicenceReview    bool              `json:"licence_review"`
	PortalPath       *string           `json:"portal_path"`
	AddedAt          time.Time         `json:"added_at"`

	Internal StoreInternal `json:"-"`
}

// StoreInternal is daemon-only state persisted with a store entry.
type StoreInternal struct {
	// UserSchedule is the user's override; nil means the manifest schedule applies.
	UserSchedule *Schedule `json:"user_schedule,omitempty"`
	// Path is the active version's directory, relative to <dock>/SnugHarbor/ (for example library/stk_.../2026-11).
	Path string `json:"path,omitempty"`
	// Files are the active version's files, relative to Path.
	Files []string `json:"files,omitempty"`
	// Meta holds adapter facts about the active version (kiwix book name, ollama model name, Overture release, ...).
	Meta map[string]string `json:"meta,omitempty"`
	// PreviousPath is the last good version, kept until the new one passes its health check.
	PreviousPath string `json:"previous_path,omitempty"`
	// SourceVersion is the newest version seen at the last check.
	SourceVersion string `json:"source_version,omitempty"`
	// ManifestVersion is the manifest version the entry was last stowed from.
	ManifestVersion string `json:"manifest_version,omitempty"`
	// ContentHash identifies the content of interval-scheduled downloads, to skip unchanged ones.
	ContentHash string `json:"content_hash,omitempty"`
}

type storeEntryDB struct {
	StoreEntry
	Internal StoreInternal `json:"_internal"`
}

// MarshalStored encodes the entry with its internal fields, for the store.
func (s *StoreEntry) MarshalStored() ([]byte, error) {
	return json.Marshal(storeEntryDB{StoreEntry: *s, Internal: s.Internal})
}

// UnmarshalStored decodes what MarshalStored wrote.
func (s *StoreEntry) UnmarshalStored(b []byte) error {
	var d storeEntryDB
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	*s = d.StoreEntry
	s.Internal = d.Internal
	return nil
}

type LogbookEvent struct {
	JobID           string    `json:"job_id"`
	Kind            string    `json:"kind"`
	Trigger         string    `json:"trigger"`
	Result          string    `json:"result"`
	Changed         bool      `json:"changed"`
	FromVersion     *string   `json:"from_version"`
	ToVersion       *string   `json:"to_version"`
	DownloadedBytes int64     `json:"downloaded_bytes"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	Message         *string   `json:"message"`
}

// Job kinds, triggers, states and phases.
const (
	JobStow     = "stow"
	JobResupply = "resupply"
	JobVerify   = "verify"
	JobMove     = "move"
	JobRemove   = "remove"

	TriggerStowPlan = "stow_plan"
	TriggerSchedule = "schedule"
	TriggerCatchUp  = "catch_up"
	TriggerManual   = "manual"
	TriggerAdopt    = "adopt"

	JobQueued    = "queued"
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobSkipped   = "skipped"

	PhaseCheck    = "check"
	PhaseStowPlan = "stow_plan"
	PhaseDownload = "download"
	PhaseVerify   = "verify"
	PhaseBuild    = "build"
	PhaseActivate = "activate"
	PhaseHealth   = "health"
	PhaseCleanup  = "cleanup"
)

// AllPhases is the pipeline order.
var AllPhases = []string{PhaseCheck, PhaseStowPlan, PhaseDownload, PhaseVerify, PhaseBuild, PhaseActivate, PhaseHealth, PhaseCleanup}

type JobPhaseState struct {
	Phase      string     `json:"phase"`
	State      string     `json:"state"` // pending | running | done | skipped | failed
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

type JobProgress struct {
	Fraction   *float64 `json:"fraction"`
	BytesDone  int64    `json:"bytes_done"`
	BytesTotal *int64   `json:"bytes_total"`
	RateBps    *int64   `json:"rate_bps"`
	EtaSeconds *int64   `json:"eta_seconds"`
	Message    *string  `json:"message"`
}

type Job struct {
	ID            string          `json:"id"`
	StoreID       string          `json:"store_id"`
	SupplyID      string          `json:"supply_id"`
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`
	Trigger       string          `json:"trigger"`
	State         string          `json:"state"`
	Phase         *string         `json:"phase"`
	Phases        []JobPhaseState `json:"phases"`
	Progress      JobProgress     `json:"progress"`
	WaitingReason *string         `json:"waiting_reason"`
	Attempt       int             `json:"attempt"`
	FromVersion   *string         `json:"from_version"`
	ToVersion     *string         `json:"to_version"`
	StowPlanID    *string         `json:"stow_plan_id"`
	CreatedAt     time.Time       `json:"created_at"`
	StartedAt     *time.Time      `json:"started_at"`
	FinishedAt    *time.Time      `json:"finished_at"`
	ResultMessage *string         `json:"result_message"`
	Error         *Problem        `json:"error"`
}

type QueueLimits struct {
	LargeDownloads      int   `json:"large_downloads"`
	SmallDownloads      int   `json:"small_downloads"`
	Builds              int   `json:"builds"`
	LargeThresholdBytes int64 `json:"large_threshold_bytes"`
}

type Queue struct {
	Paused  bool        `json:"paused"`
	Running []Job       `json:"running"`
	Queued  []Job       `json:"queued"`
	Limits  QueueLimits `json:"limits"`
}

// StowPlanChange is one requested change: op add, remove, change or move.
type StowPlanChange struct {
	Op       string    `json:"op"`
	SupplyID string    `json:"supply_id,omitempty"`
	StoreID  string    `json:"store_id,omitempty"`
	Variant  string    `json:"variant,omitempty"`
	Params   Params    `json:"params,omitempty"`
	DockID   string    `json:"dock_id,omitempty"`
	Schedule *Schedule `json:"schedule,omitempty"`
}

type Resolution struct {
	State            string   `json:"state"` // pending | resolved | failed | not_needed
	Version          *string  `json:"version,omitempty"`
	DownloadBytes    int64    `json:"download_bytes"`
	StoredBytes      int64    `json:"stored_bytes"`
	TransientBytes   int64    `json:"transient_bytes"`
	DeltaStoredBytes int64    `json:"delta_stored_bytes"`
	Accuracy         string   `json:"accuracy,omitempty"`
	Fallback         bool     `json:"fallback"`
	RAMBytes         *int64   `json:"ram_bytes,omitempty"`
	Error            *Problem `json:"error,omitempty"`
}

type PlannedChange struct {
	ChangeID      string         `json:"change_id"`
	Change        StowPlanChange `json:"change"`
	AddedBy       string         `json:"added_by"` // user | loadout | requires | suggestion
	SupplyID      string         `json:"supply_id"`
	Title         string         `json:"title"`
	Category      string         `json:"category"`
	Variant       string         `json:"variant"`
	DockID        string         `json:"dock_id"`
	LicenceReview bool           `json:"licence_review"`
	Resolution    Resolution     `json:"resolution"`
}

type CategoryBytes struct {
	Category string `json:"category"`
	Bytes    int64  `json:"bytes"`
	Count    int    `json:"count"`
}

type PeakFrom struct {
	ChangeID string `json:"change_id,omitempty"`
	StoreID  string `json:"store_id,omitempty"`
}

type DockPlan struct {
	DockID            string          `json:"dock_id"`
	Name              string          `json:"name"`
	CapacityBytes     int64           `json:"capacity_bytes"`
	FreeBytes         int64           `json:"free_bytes"`
	StoresUsedBytes   int64           `json:"stores_used_bytes"`
	AvailableBytes    int64           `json:"available_bytes"`
	SteadyBeforeBytes int64           `json:"steady_before_bytes"`
	SteadyBytes       int64           `json:"steady_bytes"`
	OverheadBytes     int64           `json:"overhead_bytes"`
	PeakExtraBytes    int64           `json:"peak_extra_bytes"`
	PeakExtraFrom     *PeakFrom       `json:"peak_extra_from,omitempty"`
	PeakBytes         int64           `json:"peak_bytes"`
	ReserveBytes      int64           `json:"reserve_bytes"`
	HeadroomBytes     int64           `json:"headroom_bytes"`
	Fit               string          `json:"fit"`
	ByCategory        []CategoryBytes `json:"by_category"`
}

type StowPlanModel struct {
	ChangeID       string `json:"change_id,omitempty"`
	SupplyID       string `json:"supply_id"`
	Variant        string `json:"variant"`
	RAMBytes       int64  `json:"ram_bytes"`
	GPUBudgetBytes int64  `json:"gpu_budget_bytes"`
	Fit            string `json:"fit"`
}

type StowPlanIssue struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Overridable bool   `json:"overridable"`
	DockID      string `json:"dock_id,omitempty"`
	ChangeID    string `json:"change_id,omitempty"`
}

type Suggestion struct {
	ID               string         `json:"id"`
	Kind             string         `json:"kind"`
	Title            string         `json:"title"`
	SavesBytes       int64          `json:"saves_bytes"`
	DockID           string         `json:"dock_id"`
	Change           StowPlanChange `json:"change"`
	ReplacesChangeID *string        `json:"replaces_change_id"`
	Resolves         bool           `json:"resolves"`
}

type StowPlanTotals struct {
	DownloadBytes    int64  `json:"download_bytes"`
	StoredAfterBytes int64  `json:"stored_after_bytes"`
	StoredDeltaBytes int64  `json:"stored_delta_bytes"`
	EstimatedSeconds *int64 `json:"estimated_seconds"`
	BandwidthBps     *int64 `json:"bandwidth_bps"`
	BandwidthSource  string `json:"bandwidth_source"` // measured | probe | unknown
	HasEstimates     bool   `json:"has_estimates"`
}

type Acknowledgement struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons"`
	Text     string   `json:"text"`
}

// Stow plan statuses.
const (
	StowPlanResolving = "resolving"
	StowPlanReady     = "ready"
	StowPlanFailed    = "failed"
	StowPlanStale     = "stale"
	StowPlanApplied   = "applied"
	StowPlanDiscarded = "discarded"
)

type StowPlan struct {
	ID              string          `json:"id"`
	Status          string          `json:"status"`
	Fit             string          `json:"fit"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	ExpiresAt       *time.Time      `json:"expires_at,omitempty"`
	LoadoutID       *string         `json:"loadout_id"`
	Changes         []PlannedChange `json:"changes"`
	Docks           []DockPlan      `json:"docks"`
	Categories      []CategoryBytes `json:"categories"`
	Totals          StowPlanTotals  `json:"totals"`
	Models          []StowPlanModel `json:"models"`
	Blockers        []StowPlanIssue `json:"blockers"`
	Warnings        []StowPlanIssue `json:"warnings"`
	Suggestions     []Suggestion    `json:"suggestions"`
	Acknowledgement Acknowledgement `json:"acknowledgement"`
	JobIDs          []string        `json:"job_ids,omitempty"`
}

type LoadoutSelection struct {
	ID     string `json:"id"`
	DockID string `json:"dock_id,omitempty"`
	Params Params `json:"params,omitempty"`
}

type StowPlanRequest struct {
	Changes []StowPlanChange  `json:"changes,omitempty"`
	Loadout *LoadoutSelection `json:"loadout,omitempty"`
}

type ApplyStowPlanRequest struct {
	Override        bool   `json:"override"`
	Acknowledgement string `json:"acknowledgement,omitempty"`
}

type SizeFile struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	URL   string `json:"url,omitempty"`
}

type SizeResolution struct {
	SupplyID       string     `json:"supply_id"`
	Variant        string     `json:"variant"`
	Version        *string    `json:"version"`
	DownloadBytes  int64      `json:"download_bytes"`
	StoredBytes    int64      `json:"stored_bytes"`
	TransientBytes int64      `json:"transient_bytes"`
	Accuracy       string     `json:"accuracy"`
	Fallback       bool       `json:"fallback"`
	RAMBytes       *int64     `json:"ram_bytes,omitempty"`
	ResolvedAt     time.Time  `json:"resolved_at"`
	Files          []SizeFile `json:"files,omitempty"`
}

type Dock struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	MountPoint           *string  `json:"mount_point"`
	Kind                 string   `json:"kind"` // internal | external
	Filesystem           string   `json:"filesystem"`
	State                string   `json:"state"` // online | offline | readonly
	Adopted              bool     `json:"adopted"`
	Prepared             *bool    `json:"prepared,omitempty"`
	Primary              bool     `json:"primary"`
	HoldsModels          bool     `json:"holds_models"`
	Fast                 bool     `json:"fast"`
	CapacityBytes        int64    `json:"capacity_bytes"`
	FreeBytes            int64    `json:"free_bytes"`
	StoresUsedBytes      int64    `json:"stores_used_bytes"`
	ReserveBytes         int64    `json:"reserve_bytes"`
	ReserveOverrideBytes *int64   `json:"reserve_override_bytes"`
	EntryCount           int      `json:"entry_count"`
	Issues               []string `json:"issues"`
}

type DownloadSettings struct {
	BandwidthLimitBps *int64      `json:"bandwidth_limit_bps"`
	DefaultWindow     *TimeWindow `json:"default_window"`
	MaxSmallDownloads int         `json:"max_small_downloads"`
}

type StorageSettings struct {
	ReservePercent  float64 `json:"reserve_percent"`
	ReserveMinBytes int64   `json:"reserve_min_bytes"`
}

type ManifestSettings struct {
	URL      string `json:"url"`
	AutoSync bool   `json:"auto_sync"`
}

type Settings struct {
	Downloads        DownloadSettings `json:"downloads"`
	Storage          StorageSettings  `json:"storage"`
	Manifest         ManifestSettings `json:"manifest"`
	SetupCompletedAt *time.Time       `json:"setup_completed_at"`
}

// DefaultSettings returns the documented defaults.
func DefaultSettings(manifestURL string) Settings {
	return Settings{
		Downloads: DownloadSettings{MaxSmallDownloads: 3},
		Storage:   StorageSettings{ReservePercent: 10, ReserveMinBytes: 20_000_000_000},
		Manifest:  ManifestSettings{URL: manifestURL, AutoSync: true},
	}
}

type Subject struct {
	StoreID    string `json:"store_id,omitempty"`
	JobID      string `json:"job_id,omitempty"`
	StowPlanID string `json:"stow_plan_id,omitempty"`
	ServiceID  string `json:"service_id,omitempty"`
	DockID     string `json:"dock_id,omitempty"`
	SupplyID   string `json:"supply_id,omitempty"`
}

type Alert struct {
	ID             string     `json:"id"`
	Code           string     `json:"code"`
	Severity       string     `json:"severity"`
	Title          string     `json:"title"`
	Message        string     `json:"message"`
	State          string     `json:"state"`
	CreatedAt      time.Time  `json:"created_at"`
	LastSeenAt     time.Time  `json:"last_seen_at"`
	Count          int        `json:"count"`
	AcknowledgedAt *time.Time `json:"acknowledged_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
	Subject        Subject    `json:"subject"`
}

type Service struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Kind        string     `json:"kind"` // builtin | supervised
	Phase       string     `json:"phase"`
	State       string     `json:"state"`
	StateReason *string    `json:"state_reason"`
	Port        *int       `json:"port"`
	Path        *string    `json:"path"`
	Version     *string    `json:"version"`
	PID         *int       `json:"pid"`
	StartedAt   *time.Time `json:"started_at"`
	Restarts    int        `json:"restarts"`
	LastProbeAt *time.Time `json:"last_probe_at"`
	LastProbeOK *bool      `json:"last_probe_ok"`
	LastError   *string    `json:"last_error"`
	MemoryBytes *int64     `json:"memory_bytes,omitempty"`
	Serving     int        `json:"serving"`
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }
