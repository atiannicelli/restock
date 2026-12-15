package adminapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/aimodel"
	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ask"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Services lists and controls the managed services.
type Services interface {
	Services(ctx context.Context) []model.Service
	Service(ctx context.Context, id string) (*model.Service, bool)
	Start(ctx context.Context, id string) (*model.Service, error)
	Stop(ctx context.Context, id string) (*model.Service, error)
	Restart(ctx context.Context, id string) (*model.Service, error)
	// OllamaState reports the Ollama service state, its version and whether it runs on the GPU.
	OllamaState(ctx context.Context) (state string, version *string, gpu *bool)
	// LoadedModels lists the models Ollama has in memory.
	LoadedModels(ctx context.Context) ([]string, error)
}

// AI reports and configures Ask; *ask.Service satisfies it.
type AI interface {
	AISettings(ctx context.Context) (ask.AiSettings, error)
	PatchAISettings(ctx context.Context, patch json.RawMessage) (ask.AiSettings, error)
	AskStatus(ctx context.Context) (available bool, reason *string, queueDepth, sessions int)
	ChatModel(ctx context.Context) *ask.Model
	EmbeddingChoice(ctx context.Context) *ask.Model
}

var serviceIDs = []string{"gateway", "search", "kiwix", "ollama", "kolibri", "jellyfin", "immich", "open-webui"}

func (s *Server) services() (Services, error) {
	if s.d.Services == nil {
		return nil, problem.Internal("The service supervisor is not running.")
	}
	return s.d.Services, nil
}

func serviceID(r *http.Request) (string, error) {
	id := r.PathValue("service_id")
	if !slices.Contains(serviceIDs, id) {
		return "", problem.NotFound("No such service.")
	}
	return id, nil
}

func (s *Server) listServices(w http.ResponseWriter, r *http.Request) error {
	sv, err := s.services()
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"services": nonNil(sv.Services(r.Context()))})
	return nil
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) error {
	id, err := serviceID(r)
	if err != nil {
		return err
	}
	sv, err := s.services()
	if err != nil {
		return err
	}
	svc, ok := sv.Service(r.Context(), id)
	if !ok {
		return problem.NotFound("No such service.")
	}
	api.OK(w, svc)
	return nil
}

func (s *Server) serviceAction(action string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := serviceID(r)
		if err != nil {
			return err
		}
		sv, err := s.services()
		if err != nil {
			return err
		}
		var svc *model.Service
		switch action {
		case "start":
			svc, err = sv.Start(r.Context(), id)
		case "stop":
			svc, err = sv.Stop(r.Context(), id)
		default:
			svc, err = sv.Restart(r.Context(), id)
		}
		if err != nil {
			return err
		}
		api.Accepted(w, svc)
		return nil
	}
}

func (s *Server) serviceLog(w http.ResponseWriter, r *http.Request) error {
	id, err := serviceID(r)
	if err != nil {
		return err
	}
	tail, err := api.IntParam(r, "tail", 200, 1, 10000)
	if err != nil {
		return err
	}
	lines := s.readLog(id, tail, time.Time{})
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	for _, l := range lines {
		io.WriteString(w, l+"\n")
	}
	return nil
}

func (s *Server) ai() (AI, error) {
	if s.d.AI == nil {
		return nil, problem.Internal("Ask is not running.")
	}
	return s.d.AI, nil
}

type aiModel struct {
	StoreID       string   `json:"store_id"`
	SupplyID      string   `json:"supply_id"`
	Variant       string   `json:"variant"`
	OllamaName    string   `json:"ollama_name"`
	Family        string   `json:"family"`
	Capabilities  []string `json:"capabilities"`
	Roles         []string `json:"roles"`
	ContextLength int      `json:"context_length,omitempty"`
	RAMBytes      int64    `json:"ram_bytes"`
	Fit           string   `json:"fit"`
	Loaded        bool     `json:"loaded"`
}

type ollamaInfo struct {
	State   string  `json:"state"`
	Version *string `json:"version"`
	GPU     *bool   `json:"gpu"`
}

type askInfo struct {
	Available  bool    `json:"available"`
	Reason     *string `json:"reason"`
	QueueDepth int     `json:"queue_depth"`
	Sessions   int     `json:"sessions"`
}

type aiState struct {
	Ollama         ollamaInfo `json:"ollama"`
	MemoryBytes    int64      `json:"memory_bytes"`
	GPUBudgetBytes int64      `json:"gpu_budget_bytes"`
	Models         []aiModel  `json:"models"`
	ChatModel      *string    `json:"chat_model"`
	EmbeddingModel *string    `json:"embedding_model"`
	VisionModel    *string    `json:"vision_model"`
	Ask            askInfo    `json:"ask"`
}

func ollamaKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if !strings.Contains(name, ":") {
		name += ":latest"
	}
	return name
}

func (s *Server) memory() (mem, budget int64) {
	h := sysinfo.Get()
	return h.MemoryBytes, sysinfo.BudgetLess(h.MemoryBytes, h.GPUWorkingSetBytes, sysinfo.Reserved())
}

func (s *Server) aiState(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := s.ai()
	if err != nil {
		return err
	}
	st := aiState{Ollama: ollamaInfo{State: "unavailable"}, Models: []aiModel{}}
	st.MemoryBytes, st.GPUBudgetBytes = s.memory()
	loaded := map[string]bool{}
	if s.d.Services != nil {
		st.Ollama.State, st.Ollama.Version, st.Ollama.GPU = s.d.Services.OllamaState(ctx)
		names, _ := s.d.Services.LoadedModels(ctx)
		for _, n := range names {
			loaded[ollamaKey(n)] = true
		}
	}
	stowed, err := aimodel.List(ctx, s.d.DB, s.d.Manifest.Store.Snapshot())
	if err != nil {
		return err
	}
	for _, m := range stowed {
		st.Models = append(st.Models, aiModel{
			StoreID: m.Entry.ID, SupplyID: m.Entry.SupplyID, Variant: m.Entry.Variant, OllamaName: m.Name,
			Family: m.Item.Model.Family, Capabilities: nonNil(m.Item.Model.Capabilities), Roles: nonNil(m.Item.Model.Roles),
			ContextLength: m.Item.Model.ContextLength, RAMBytes: m.RAMBytes, Fit: sysinfo.Fit(m.RAMBytes, st.GPUBudgetBytes),
			Loaded: loaded[ollamaKey(m.Name)],
		})
	}
	if c := a.ChatModel(ctx); c != nil && c.StoreID != "" {
		st.ChatModel = &c.StoreID
	}
	if e := a.EmbeddingChoice(ctx); e != nil && e.StoreID != "" {
		st.EmbeddingModel = &e.StoreID
	}
	if set, err := a.AISettings(ctx); err == nil {
		st.VisionModel = visionModel(set.VisionModel, st.Models)
	}
	st.Ask.Available, st.Ask.Reason, st.Ask.QueueDepth, st.Ask.Sessions = a.AskStatus(ctx)
	api.OK(w, st)
	return nil
}

// visionModel is the configured vision model when it is stowed, otherwise the largest stowed vision model that
// fits.
func visionModel(configured *string, models []aiModel) *string {
	var best *string
	for i := range models {
		m := &models[i]
		if !slices.Contains(m.Roles, "vision") {
			continue
		}
		if configured != nil && *configured == m.StoreID {
			return &m.StoreID
		}
		if best == nil && m.Fit != sysinfo.TooLarge {
			best = &m.StoreID
		}
	}
	return best
}

func (s *Server) aiSettings(w http.ResponseWriter, r *http.Request) error {
	a, err := s.ai()
	if err != nil {
		return err
	}
	set, err := a.AISettings(r.Context())
	if err != nil {
		return err
	}
	api.OK(w, set)
	return nil
}

func (s *Server) patchAISettings(w http.ResponseWriter, r *http.Request) error {
	var raw json.RawMessage
	if err := api.Decode(r, &raw, false); err != nil {
		return err
	}
	a, err := s.ai()
	if err != nil {
		return err
	}
	set, err := a.PatchAISettings(r.Context(), raw)
	if err != nil {
		return err
	}
	api.OK(w, set)
	return nil
}

type aiRecommendation struct {
	SupplyID    string  `json:"supply_id"`
	Variant     string  `json:"variant"`
	Title       string  `json:"title"`
	Role        string  `json:"role"`
	RAMBytes    int64   `json:"ram_bytes"`
	ApproxBytes int64   `json:"approx_bytes"`
	Fit         string  `json:"fit"`
	Recommended bool    `json:"recommended"`
	Stowed      bool    `json:"stowed"`
	Reason      *string `json:"reason"`
}

var roleOrder = map[string]int{"ask": 0, "embedding": 1, "vision": 2}

func (s *Server) aiRecommendations(w http.ResponseWriter, r *http.Request) error {
	mem, budget := s.memory()
	entries, err := store.List[model.StoreEntry](r.Context(), s.d.DB, store.KindStore, store.Query{})
	if err != nil {
		return err
	}
	stowed := map[string]bool{}
	for _, e := range entries {
		stowed[e.SupplyID+"/"+e.Variant] = true
	}
	recs := []aiRecommendation{}
	for _, it := range s.d.Manifest.Store.Snapshot().Supplies() {
		if it.Model == nil || it.Hidden {
			continue
		}
		available := available(&it)
		for _, role := range it.Model.Roles {
			for _, v := range it.Variants {
				rec := aiRecommendation{SupplyID: it.ID, Variant: v.ID, Title: it.Title + " " + v.Title, Role: role,
					RAMBytes: v.RAMBytes, ApproxBytes: v.ApproxBytes, Fit: sysinfo.Fit(v.RAMBytes, budget),
					Stowed: stowed[it.ID+"/"+v.ID]}
				switch {
				case !available:
					rec.Reason = reason("Not available until a later phase.")
				case rec.Fit == sysinfo.TooLarge:
					rec.Reason = reason("Needs more memory than this Mac can give the GPU.")
				case rec.Fit == sysinfo.Tight:
					rec.Reason = reason("Fits, but leaves little memory for other apps.")
				}
				recs = append(recs, rec)
			}
		}
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].Role != recs[j].Role {
			return roleOrder[recs[i].Role] < roleOrder[recs[j].Role]
		}
		if recs[i].RAMBytes != recs[j].RAMBytes {
			return recs[i].RAMBytes > recs[j].RAMBytes
		}
		return recs[i].SupplyID+"/"+recs[i].Variant < recs[j].SupplyID+"/"+recs[j].Variant
	})
	seen := map[string]bool{}
	for i := range recs {
		rc := &recs[i]
		if !seen[rc.Role] && rc.Reason == nil && rc.Fit == sysinfo.Fits {
			rc.Recommended, seen[rc.Role] = true, true
			rc.Reason = reason("The largest model that fits comfortably on this Mac.")
		}
	}
	api.OK(w, map[string]any{"memory_bytes": mem, "gpu_budget_bytes": budget, "recommendations": recs})
	return nil
}
