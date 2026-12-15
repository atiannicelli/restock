// Package ollama runs the stocked Ollama runtime under the supervisor and is the daemon's only client of its API:
// the pipeline pulls and checks models through it (core.OllamaPuller) and Ask chats through it (ollamaapi.Chatter).
package ollama

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/aimodel"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// ServiceID is the catalog serve.service and admin ServiceId of Ollama.
const ServiceID = "ollama"

// Options configure the Ollama service.
type Options struct {
	Config     *config.Config
	Supervisor *supervisor.Supervisor
	// ModelsDir returns the model store (<models volume>/SnugHarbor/models), or "" while that volume is offline.
	ModelsDir func() string
	// BaseURL is Ollama's origin. By default, http://Config.OllamaAddr().
	BaseURL string
	// Linger keeps Ollama running this long after the last pipeline call when no model is stocked (default 2 min).
	Linger time.Duration
	// StartWait bounds how long a pipeline call waits for Ollama to start (default 2 min).
	StartWait time.Duration
	Log       *slog.Logger
}

// ErrDown is returned by client calls while Ollama is not running.
var ErrDown = errors.New("ollama: not running")

// Service is the ollama core.Service (the runtime entry and every model entry) and the Ollama API client.
type Service struct {
	cfg       *config.Config
	proc      *supervisor.Process
	modelsDir func() string
	base      string
	client    *http.Client
	linger    time.Duration
	startWait time.Duration
	log       *slog.Logger

	mu       sync.Mutex
	runtime  *runtimeEntry
	models   map[string]string // stock id -> Ollama name
	ops      int
	lingerT  *time.Timer
	lingerOn bool
	version  string
	shows    map[string]showResult // by digest
}

type runtimeEntry struct {
	stockID, dir, binary, version string
}

var (
	_ core.Service      = (*Service)(nil)
	_ core.OllamaPuller = (*Service)(nil)
	_ ollamaapi.Chatter = (*Service)(nil)
)

const (
	reasonNoModels      = "No models stocked"
	reasonModelsOffline = "The models volume is offline"
)

var inferenceLibraryLine = regexp.MustCompile(`msg="inference compute".*?\blibrary=("?)([^" ]+)`)

// New returns the Ollama service and registers ollama with the supervisor.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BaseURL == "" {
		o.BaseURL = "http://" + o.Config.OllamaAddr()
	}
	if o.Linger <= 0 {
		o.Linger = 2 * time.Minute
	}
	if o.StartWait <= 0 {
		o.StartWait = 2 * time.Minute
	}
	if o.ModelsDir == nil {
		o.ModelsDir = func() string { return "" }
	}
	s := &Service{
		cfg:       o.Config,
		modelsDir: o.ModelsDir,
		base:      strings.TrimRight(o.BaseURL, "/"),
		client:    &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second}},
		linger:    o.Linger,
		startWait: o.StartWait,
		log:       o.Log.With("service", ServiceID),
		models:    map[string]string{},
		shows:     map[string]showResult{},
	}
	s.proc = o.Supervisor.Register(supervisor.Info{ID: ServiceID, Title: "Ollama", Phase: "mvp", Port: o.Config.OllamaPort})
	return s
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

// Process returns the supervised ollama process.
func (s *Service) Process() *supervisor.Process { return s.proc }

func isRuntime(sv core.Served) bool {
	return sv.Item != nil && (sv.Item.Category == "runtime" || sv.Item.ID == "runtime-ollama")
}

// ModelName is the Ollama name of a model entry: Internal.Meta["ollama_name"], else the item variant's model:tag.
func ModelName(sv core.Served) string {
	if sv.Entry != nil {
		if n := sv.Entry.Internal.Meta["ollama_name"]; n != "" {
			return n
		}
	}
	if sv.Item == nil {
		return ""
	}
	variant := ""
	if sv.Entry != nil {
		variant = sv.Entry.Variant
	}
	return aimodel.OllamaName(sv.Item, variant)
}

// Activate implements core.Service. The runtime entry sets the binary; a model entry makes Ollama wanted.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return fmt.Errorf("ollama: activate without an entry: %w", core.ErrFormat)
	}
	if isRuntime(sv) {
		bin, err := findBinary(sv.Dir, "ollama")
		if err != nil {
			return err
		}
		rt := &runtimeEntry{stockID: sv.Entry.ID, dir: sv.Dir, binary: bin}
		if sv.Entry.Version != nil {
			rt.version = *sv.Entry.Version
		}
		s.mu.Lock()
		s.runtime = rt
		s.mu.Unlock()
		s.Refresh(ctx)
		return nil
	}
	name := ModelName(sv)
	if name == "" {
		return fmt.Errorf("ollama: %s has no model name: %w", sv.Entry.ItemID, core.ErrFormat)
	}
	s.mu.Lock()
	s.models[sv.Entry.ID] = name
	s.mu.Unlock()
	s.Refresh(ctx)
	return nil
}

// Deactivate implements core.Service. It leaves the model in Ollama's store; the adapter removes old versions.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	s.mu.Lock()
	if isRuntime(sv) {
		if s.runtime != nil && s.runtime.stockID == sv.Entry.ID && (sv.Dir == "" || sv.Dir == s.runtime.dir) {
			s.runtime = nil
		}
	} else {
		delete(s.models, sv.Entry.ID)
	}
	s.mu.Unlock()
	s.Refresh(ctx)
	return nil
}

// Health implements core.Service. For the runtime it waits for Ollama when it is wanted; for a model it checks the
// model is in the store and answers a one-token generation (or a one-input embedding for embedding-only models).
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if isRuntime(sv) {
		s.mu.Lock()
		rt := s.runtime
		s.mu.Unlock()
		if rt == nil {
			return fmt.Errorf("ollama: runtime not active: %w", core.ErrNotFound)
		}
		if _, err := os.Stat(rt.binary); err != nil {
			return fmt.Errorf("ollama: %w", err)
		}
		if !s.wanted() {
			return nil
		}
		wctx, cancel := context.WithTimeout(ctx, s.startWait)
		defer cancel()
		if err := s.proc.WaitRunning(wctx); err != nil {
			return fmt.Errorf("ollama: %w", err)
		}
		_, err := s.Version(ctx)
		return err
	}
	name := ModelName(sv)
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if _, ok, err := s.Has(ctx, name); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("ollama: model %s is not in the store: %w", name, core.ErrNotFound)
	}
	show, err := s.show(ctx, name)
	if err != nil {
		return err
	}
	if contains(show.Capabilities, "embedding") && !contains(show.Capabilities, "completion") {
		_, err = s.Embed(ctx, name, []string{"ok"})
		return err
	}
	_, err = s.generate(ctx, name, "Reply with OK.", 1)
	return err
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Service) wanted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtime != nil && s.modelsDir() != "" && (len(s.models) > 0 || s.ops > 0 || s.lingerOn)
}

// Refresh re-applies the runtime, models directory and wanted state, for example after the models volume comes
// back or the models volume preference changes.
func (s *Service) Refresh(context.Context) {
	s.mu.Lock()
	rt, n, busy := s.runtime, len(s.models), s.ops > 0 || s.lingerOn
	dir := s.modelsDir()
	s.mu.Unlock()
	s.proc.SetServing(n)
	if rt == nil {
		s.proc.SetSpec(nil, "")
		return
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			s.log.Warn("ollama: create models directory", "dir", dir, "err", err)
		}
	}
	home := filepath.Join(s.cfg.StateDir, "ollama")
	if err := os.MkdirAll(home, 0o700); err != nil {
		s.log.Warn("ollama: create home", "dir", home, "err", err)
	}
	s.proc.SetSpec(&supervisor.Spec{
		Binary: rt.binary,
		Args:   []string{"serve"},
		Env: []string{
			"HOME=" + home,
			"OLLAMA_HOST=" + s.cfg.OllamaAddr(),
			"OLLAMA_MODELS=" + dir,
			"OLLAMA_MAX_LOADED_MODELS=2",
			"OLLAMA_NUM_PARALLEL=1",
			"OLLAMA_KEEP_ALIVE=30m",
			"OLLAMA_NOPRUNE=1",
			"OLLAMA_NO_CLOUD=1",
		},
		Dir:     home,
		Version: rt.version,
		Probe:   supervisor.HTTPProbe(s.client, s.base+"/api/version"),
	}, "")
	switch {
	case dir == "":
		s.proc.Want(false, reasonModelsOffline)
	case n > 0 || busy:
		s.proc.Want(true, "")
	default:
		s.proc.Want(false, reasonNoModels)
	}
}

// acquire makes Ollama wanted for a pipeline call (a pull before any model is stocked, say) and waits until it
// runs. release lets it stop again after the linger period when nothing else needs it.
func (s *Service) acquire(ctx context.Context) (release func(), err error) {
	s.mu.Lock()
	if s.runtime == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: the Ollama runtime is not stocked", ErrDown)
	}
	if s.modelsDir() == "" {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: the models volume is offline", ErrDown)
	}
	s.ops++
	if s.lingerT != nil {
		s.lingerT.Stop()
		s.lingerT = nil
	}
	s.lingerOn = false
	s.mu.Unlock()
	s.Refresh(ctx)
	release = func() {
		s.mu.Lock()
		s.ops--
		if s.ops == 0 {
			s.lingerOn = true
			s.lingerT = time.AfterFunc(s.linger, func() {
				s.mu.Lock()
				if s.ops == 0 {
					s.lingerOn = false
					s.lingerT = nil
				}
				s.mu.Unlock()
				s.Refresh(context.Background())
			})
		}
		s.mu.Unlock()
	}
	wctx, cancel := context.WithTimeout(ctx, s.startWait)
	defer cancel()
	if err := s.proc.WaitRunning(wctx); err != nil {
		release()
		return nil, fmt.Errorf("%w: %v", ErrDown, err)
	}
	return release, nil
}

// up waits briefly for a starting Ollama and fails fast when it is stopped.
func (s *Service) up(ctx context.Context) error {
	switch s.proc.State() {
	case supervisor.Running, supervisor.Unhealthy:
		return nil
	case supervisor.Starting:
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.proc.WaitRunning(wctx); err == nil {
			return nil
		}
	}
	return fmt.Errorf("%w (%s)", ErrDown, s.proc.State())
}

// OllamaState reports the service state, Ollama's version and whether it runs on the GPU (nil when unknown), for
// the admin API's GET /ai.
func (s *Service) OllamaState(ctx context.Context) (state string, version *string, gpu *bool) {
	state = s.proc.State()
	s.mu.Lock()
	v := s.version
	if v == "" && s.runtime != nil {
		v = s.runtime.version
	}
	s.mu.Unlock()
	if state == supervisor.Running || state == supervisor.Unhealthy {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if got, err := s.Version(cctx); err == nil {
			v = got
		}
		if rm, err := s.Running(cctx); err == nil && len(rm) > 0 {
			on := false
			for _, m := range rm {
				on = on || m.SizeVRAM > 0
			}
			gpu = &on
		}
	}
	if gpu == nil {
		gpu = s.gpuFromLog()
	}
	if v != "" {
		version = &v
	}
	return state, version, gpu
}

// gpuFromLog reads the inference compute line Ollama logs at startup.
func (s *Service) gpuFromLog() *bool {
	tail, err := s.proc.LogTail(2000)
	if err != nil {
		return nil
	}
	var lib string
	for _, m := range inferenceLibraryLine.FindAllStringSubmatch(tail, -1) {
		lib = m[2]
	}
	if lib == "" {
		return nil
	}
	on := !strings.EqualFold(lib, "cpu")
	return &on
}

// LoadedModels returns the names of the models Ollama has in memory.
func (s *Service) LoadedModels(ctx context.Context) ([]string, error) {
	rm, err := s.Running(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rm))
	for _, m := range rm {
		out = append(out, m.Name)
	}
	return out, nil
}

func findBinary(dir, name string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("ollama: no runtime directory: %w", core.ErrFormat)
	}
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != name {
			return nil
		}
		st, err := os.Stat(p)
		if err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("ollama: scan %s: %w", dir, err)
	}
	if found == "" {
		return "", fmt.Errorf("ollama: %s not found in %s: %w", name, dir, core.ErrFormat)
	}
	return found, nil
}
