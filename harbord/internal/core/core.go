// Package core defines the interfaces shared by adapters, the pre-flight planner and the restock pipeline.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Request identifies what to stock: an item, a variant, its effective source config and parameters.
type Request struct {
	Item    *catalog.Item
	Variant string
	// Config is the item's source config with the variant's merge patch applied.
	Config json.RawMessage
	Params model.Params
	// Credentials for items that need a login, or nil.
	Credentials *Credentials
}

type Credentials struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password"`
}

// Region returns the region parameter, or nil.
func (r Request) Region() *model.Region {
	reg, _ := r.Params.Region()
	return reg
}

// RemoteFile is one file of a version.
type RemoteFile struct {
	// Name is the file name in the version folder, possibly with subdirectories ("base.pmtiles").
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
	// Mirrors are alternative URLs tried in order when URL fails.
	Mirrors []string `json:"mirrors,omitempty"`
	// Bytes is the expected size, or -1 when unknown.
	Bytes    int64     `json:"bytes"`
	Checksum *Checksum `json:"checksum,omitempty"`
	// Licence records a per-file licence for collections whose parts differ.
	Licence string `json:"licence,omitempty"`
}

type Checksum struct {
	Algorithm string `json:"algorithm"` // sha256 | sha1 | md5 | blake3
	Value     string `json:"value"`     // lower-case hex
}

// Version is what Check found: the newest version at the source and how to get it.
type Version struct {
	// ID identifies the version: an OPDS date and flavour, an ETag, a release tag, a inventory digest, an Overture
	// release. Two checks returning the same ID mean nothing changed.
	ID    string       `json:"id"`
	Files []RemoteFile `json:"files"`
	// Meta carries adapter-specific state from Check to the later phases (for example the Overture release and the
	// region bbox). It must be JSON-serialisable so an interrupted job can resume.
	Meta map[string]any `json:"meta,omitempty"`
	// ContentHash, when set, identifies the content regardless of ID (interval schedules replace only when it differs).
	ContentHash string `json:"content_hash,omitempty"`
	// PublishedAt is when the source published the version, if known.
	PublishedAt *time.Time `json:"published_at,omitempty"`
}

// Size is a resolver's answer: the download size of a version.
type Size struct {
	DownloadBytes int64
	Accuracy      string // exact | estimate
	Files         []model.SizeFile
}

// Progress reports download or build progress. total is -1 when unknown.
type Progress func(done, total int64, message string)

// Env gives adapters what they need from the daemon.
type Env struct {
	// HTTP is the outbound client. It refuses requests in offline mode.
	HTTP *http.Client
	Log  *slog.Logger
	// Ollama pulls models through the supervised Ollama, or is nil when Ollama is not running.
	Ollama OllamaPuller
	// WorkDir is a scratch directory on the entry's volume, for temporary files during a build.
	WorkDir string
	// BandwidthLimit caps download speed in bytes per second (0 = unlimited).
	BandwidthLimit int64
}

// OllamaPuller is the slice of the Ollama client the ollama-registry adapter uses.
type OllamaPuller interface {
	Pull(ctx context.Context, name string, progress Progress) error
	Has(ctx context.Context, name string) (digest string, ok bool, err error)
	Delete(ctx context.Context, name string) error
	Generate(ctx context.Context, name, prompt string) (string, error)
}

// Adapter knows how to find, size, fetch, verify and build one kind of source.
//
// The pipeline calls Check, then Size (pre-flight), then Fetch into an empty staging directory, then Verify, then
// Build. After Build, the staging directory's "out" subfolder (or the staging directory itself if "out" does not
// exist) holds exactly the files of the new version, which activation renames into place.
type Adapter interface {
	Name() string
	Check(ctx context.Context, env *Env, req Request) (*Version, error)
	Fetch(ctx context.Context, env *Env, req Request, v *Version, staging string, p Progress) error
	Verify(ctx context.Context, env *Env, req Request, v *Version, staging string) error
	Build(ctx context.Context, env *Env, req Request, v *Version, staging string, p Progress) error
}

// Resolver measures a version's download size before anything downloads (catalog size.resolver).
type Resolver interface {
	Name() string
	Resolve(ctx context.Context, env *Env, req Request, v *Version) (*Size, error)
}

// ExternalStore marks adapters whose content lives outside the version folder (Ollama models live in the Ollama
// model store). Activation then records the version without renaming files, and cleanup asks the adapter to remove
// the old version.
type ExternalStore interface {
	RemoveVersion(ctx context.Context, env *Env, req Request, version string) error
}

// Registry maps adapter and resolver names to implementations.
type Registry struct {
	Adapters  map[string]Adapter
	Resolvers map[string]Resolver
}

func NewRegistry() *Registry {
	return &Registry{Adapters: map[string]Adapter{}, Resolvers: map[string]Resolver{}}
}

func (r *Registry) AddAdapter(a Adapter)   { r.Adapters[a.Name()] = a }
func (r *Registry) AddResolver(s Resolver) { r.Resolvers[s.Name()] = s }

var ErrUnknownAdapter = errors.New("unknown adapter")

func (r *Registry) Adapter(name string) (Adapter, error) {
	a, ok := r.Adapters[name]
	if !ok {
		return nil, ErrUnknownAdapter
	}
	return a, nil
}

// Errors adapters return so the pipeline and the APIs can classify failures.
var (
	// ErrOffline: the request was refused because harbord is offline.
	ErrOffline = errors.New("offline")
	// ErrNotFound: the source no longer has the item (for example an OPDS book that was removed).
	ErrNotFound = errors.New("not found at source")
	// ErrChecksum: a downloaded file doesn't match its published checksum.
	ErrChecksum = errors.New("checksum mismatch")
	// ErrFormat: a downloaded file failed its format check.
	ErrFormat = errors.New("format check failed")
	// ErrCredentials: the source needs credentials that are missing or wrong.
	ErrCredentials = errors.New("credentials required")
)
