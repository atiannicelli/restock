// Package ollama implements the ollama-registry adapter and the ollama-manifest size resolver. Models are pulled
// through the supervised Ollama into its own store, so the adapter is a core.ExternalStore.
package ollama

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Name is the adapter name in the manifest.
const Name = "ollama-registry"

// DefaultRegistry is the public Ollama registry.
const DefaultRegistry = "https://registry.ollama.ai"

// ManifestType is the media type the registry serves model manifests as.
const ManifestType = "application/vnd.docker.distribution.manifest.v2+json"

// ErrNotRunning is returned when an Ollama operation is needed but the runtime isn't running.
var ErrNotRunning = errors.New("the Ollama runtime isn't running")

var (
	modelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)?$`)
	tagRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// Config is $defs/config-ollama-registry.
type Config struct {
	Registry string `json:"registry,omitempty"`
	Model    string `json:"model"`
	Tag      string `json:"tag"`
}

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if !modelRe.MatchString(c.Model) || !tagRe.MatchString(c.Tag) {
		return nil, fmt.Errorf("%s: bad model %q or tag %q", Name, c.Model, c.Tag)
	}
	if c.Registry == "" {
		c.Registry = DefaultRegistry
	}
	c.Registry = strings.TrimRight(c.Registry, "/")
	return &c, nil
}

// repo is the registry repository path (library/<model> for un-namespaced models).
func (c *Config) repo() string {
	if strings.Contains(c.Model, "/") {
		return c.Model
	}
	return "library/" + c.Model
}

// PullName is the name Ollama knows the model by.
func (c *Config) PullName() string {
	if c.Registry == DefaultRegistry {
		return c.Model + ":" + c.Tag
	}
	host := c.Registry
	if u, err := url.Parse(c.Registry); err == nil && u.Host != "" {
		host = u.Host
	}
	return host + "/" + c.repo() + ":" + c.Tag
}

// Descriptor is a manifest's config or layer entry.
type Descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// Manifest is an Ollama model manifest.
type Manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        Descriptor   `json:"config"`
	Layers        []Descriptor `json:"layers"`
	// Digest is the sha256 of the manifest bytes, as hex.
	Digest string `json:"-"`
}

// Bytes is the total size of the config and layers.
func (m *Manifest) Bytes() int64 {
	n := m.Config.Size
	for _, l := range m.Layers {
		n += l.Size
	}
	return n
}

// FetchManifest reads the model's manifest from the registry.
func FetchManifest(ctx context.Context, env *core.Env, c *Config) (*Manifest, error) {
	u := fmt.Sprintf("%s/v2/%s/manifests/%s", c.Registry, c.repo(), url.PathEscape(c.Tag))
	h := http.Header{}
	h.Set("Accept", ManifestType)
	body, _, err := download.Get(ctx, env.HTTP, u, h, 4<<20)
	if err != nil {
		return nil, fmt.Errorf("%s: manifest for %s: %w", Name, c.PullName(), err)
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("%s: %w: manifest for %s: %v", Name, core.ErrFormat, c.PullName(), err)
	}
	if len(m.Layers) == 0 {
		return nil, fmt.Errorf("%s: %w: manifest for %s has no layers", Name, core.ErrFormat, c.PullName())
	}
	for _, l := range append([]Descriptor{m.Config}, m.Layers...) {
		if l.Size < 0 {
			return nil, fmt.Errorf("%s: %w: manifest for %s has a negative layer size", Name, core.ErrFormat, c.PullName())
		}
	}
	sum := sha256.Sum256(body)
	m.Digest = hex.EncodeToString(sum[:])
	return &m, nil
}

// VersionID is the version id for a manifest digest (hex): "sha256-<hex>", the form Ollama names blobs with, which
// is safe in file names.
func VersionID(digest string) string { return "sha256-" + normDigest(digest) }

func normDigest(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	for _, p := range []string{"sha256:", "sha256-"} {
		d = strings.TrimPrefix(d, p)
	}
	return d
}

// Adapter is the ollama-registry adapter.
type Adapter struct {
	// Smoke runs a one-token generation in Verify. Embedding models, which can't generate, pass.
	Smoke bool
}

func (Adapter) Name() string { return Name }

// Check reads the manifest; the version is its digest.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	m, err := FetchManifest(ctx, env, c)
	if err != nil {
		return nil, err
	}
	return &core.Version{
		ID:          VersionID(m.Digest),
		ContentHash: "sha256:" + m.Digest,
		Meta: map[string]any{
			"model": c.PullName(), "digest": "sha256:" + m.Digest, "bytes": m.Bytes(), "layers": len(m.Layers),
		},
	}, nil
}

// Fetch pulls the model through Ollama unless it already has this version.
func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	if env.Ollama == nil {
		return fmt.Errorf("%s: %w", Name, ErrNotRunning)
	}
	name := c.PullName()
	if d, ok, err := env.Ollama.Has(ctx, name); err == nil && ok && normDigest(d) == normDigest(v.ID) {
		return nil
	}
	if err := env.Ollama.Pull(ctx, name, p); err != nil {
		return fmt.Errorf("%s: pulling %s: %w", Name, name, err)
	}
	return nil
}

// Verify checks Ollama has the model at the version's digest (and, with Smoke, that it generates).
func (a Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	if env.Ollama == nil {
		return fmt.Errorf("%s: %w", Name, ErrNotRunning)
	}
	name := c.PullName()
	d, ok, err := env.Ollama.Has(ctx, name)
	if err != nil {
		return fmt.Errorf("%s: %s: %w", Name, name, err)
	}
	if !ok {
		return fmt.Errorf("%s: %w: Ollama does not have %s after the pull", Name, core.ErrNotFound, name)
	}
	if normDigest(d) != normDigest(v.ID) {
		return fmt.Errorf("%s: %w: Ollama has %s at %s, want %s", Name, core.ErrChecksum, name, d, v.ID)
	}
	if a.Smoke {
		if _, err := env.Ollama.Generate(ctx, name, "Hi"); err != nil && !strings.Contains(err.Error(), "does not support generate") {
			return fmt.Errorf("%s: %w: %s does not run: %v", Name, core.ErrFormat, name, err)
		}
	}
	return nil
}

// Build does nothing: the model lives in Ollama's store.
func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	return nil
}

// RemoveVersion deletes the model's tag from Ollama if the tag still points at version. A tag that has moved on
// to a newer version is left alone (Ollama already dropped the old layers).
func (Adapter) RemoveVersion(ctx context.Context, env *core.Env, req core.Request, version string) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	if env.Ollama == nil {
		return fmt.Errorf("%s: %w", Name, ErrNotRunning)
	}
	name := c.PullName()
	d, ok, err := env.Ollama.Has(ctx, name)
	if err != nil {
		return fmt.Errorf("%s: %s: %w", Name, name, err)
	}
	if !ok || normDigest(d) != normDigest(version) {
		return nil
	}
	if err := env.Ollama.Delete(ctx, name); err != nil {
		return fmt.Errorf("%s: deleting %s: %w", Name, name, err)
	}
	return nil
}

// ManifestResolver is the ollama-manifest resolver: the sum of the manifest's layer and config sizes.
type ManifestResolver struct{}

func (ManifestResolver) Name() string { return "ollama-manifest" }

func (ManifestResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	m, err := FetchManifest(ctx, env, c)
	if err != nil {
		return nil, err
	}
	size := &core.Size{DownloadBytes: m.Bytes(), Accuracy: "exact"}
	for _, l := range append([]Descriptor{m.Config}, m.Layers...) {
		size.Files = append(size.Files, model.SizeFile{Name: l.Digest, Bytes: l.Size})
	}
	if v != nil && normDigest(v.ID) != m.Digest {
		env.Log.Info("ollama manifest changed since the check", "model", c.PullName(), "was", v.ID, "now", VersionID(m.Digest))
	}
	return size, nil
}
