package volumes

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Record is what harbord remembers about a volume between runs.
type Record struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Internal        bool   `json:"internal"`
	Filesystem      string `json:"filesystem"`
	Adopted         bool   `json:"adopted"`
	Primary         bool   `json:"primary"`
	HoldsModels     bool   `json:"holds_models"`
	ReserveOverride *int64 `json:"reserve_override_bytes,omitempty"`
	LastMountPoint  string `json:"last_mount_point,omitempty"`
	LastRoot        string `json:"last_root,omitempty"`
	Capacity        int64  `json:"capacity_bytes"`
	Fast            bool   `json:"fast"`
}

// Usage reports the bytes and entry count harbord stores on a volume.
type Usage func(volumeID string) (bytes int64, entries int)

// Manager merges discovered volumes with stored records and serves the admin Volume view.
type Manager struct {
	disc  Discoverer
	db    *store.DB
	bus   *events.Bus
	log   *slog.Logger
	usage Usage
	// ReserveSettings returns the reserve percent and minimum bytes.
	reserve func() (float64, int64)

	mu      sync.RWMutex
	records map[string]*Record
	online  map[string]Info
}

func NewManager(disc Discoverer, db *store.DB, bus *events.Bus, log *slog.Logger, usage Usage, reserve func() (float64, int64)) *Manager {
	if log == nil {
		log = slog.Default()
	}
	if usage == nil {
		usage = func(string) (int64, int) { return 0, 0 }
	}
	if reserve == nil {
		reserve = func() (float64, int64) { return 10, 20_000_000_000 }
	}
	return &Manager{disc: disc, db: db, bus: bus, log: log, usage: usage, reserve: reserve,
		records: map[string]*Record{}, online: map[string]Info{}}
}

// SetUsage replaces the usage callback (the stock list is wired after the manager exists).
func (m *Manager) SetUsage(u Usage) {
	m.mu.Lock()
	m.usage = u
	m.mu.Unlock()
}

// Load reads stored records; call before the first Refresh.
func (m *Manager) Load(ctx context.Context) error {
	recs, err := store.List[Record](ctx, m.db, store.KindVolume, store.Query{})
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range recs {
		r := recs[i]
		m.records[r.ID] = &r
	}
	return nil
}

func (m *Manager) save(ctx context.Context, r *Record) {
	if err := m.db.Put(ctx, store.KindVolume, r.ID, r); err != nil {
		m.log.Error("volumes: save", "id", r.ID, "err", err)
	}
}

// Refresh rediscovers volumes. Volumes that already hold a inventory are adopted automatically; the first adopted
// internal volume becomes primary and holds models when no volume does.
func (m *Manager) Refresh(ctx context.Context) error {
	infos, err := m.disc.Discover(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	changed := map[string]bool{}
	seen := map[string]bool{}
	for _, in := range infos {
		seen[in.ID] = true
		old, wasOnline := m.online[in.ID]
		if !wasOnline || old.MountPoint != in.MountPoint || old.ReadOnly != in.ReadOnly || old.Adopted != in.Adopted {
			changed[in.ID] = true
		}
		m.online[in.ID] = in
		r := m.records[in.ID]
		if r == nil {
			r = &Record{ID: in.ID}
			m.records[in.ID] = r
			changed[in.ID] = true
		}
		r.Name, r.Internal, r.Filesystem, r.LastMountPoint, r.LastRoot, r.Capacity, r.Fast =
			in.Name, in.Internal, in.Filesystem, in.MountPoint, in.Root, in.Capacity, in.Solid
		if in.Adopted && !r.Adopted {
			r.Adopted = true
			changed[in.ID] = true
		}
	}
	for id := range m.online {
		if !seen[id] {
			delete(m.online, id)
			changed[id] = true
		}
	}
	// Drop stale records for volumes that were never adopted. A real external drive
	// reappears when it is plugged back in; keeping phantom disks (for example the
	// container runtime's disk images) only leaves confusing offline entries behind.
	for id, r := range m.records {
		if _, online := m.online[id]; online || r.Adopted || r.Internal {
			continue
		}
		delete(m.records, id)
		delete(changed, id)
		if err := m.db.Delete(ctx, store.KindVolume, id); err != nil {
			m.log.Error("volumes: delete stale record", "id", id, "err", err)
		}
	}
	m.ensureDefaultsLocked()
	var recs []*Record
	for id := range changed {
		if r := m.records[id]; r != nil {
			recs = append(recs, r)
		}
	}
	m.mu.Unlock()
	for _, r := range recs {
		m.save(ctx, r)
		if v, ok := m.Get(r.ID); ok && m.bus != nil {
			m.bus.Publish(events.VolumeChanged, v)
		}
	}
	return nil
}

func (m *Manager) ensureDefaultsLocked() {
	var primary, models bool
	for _, r := range m.records {
		primary = primary || (r.Primary && r.Adopted)
		models = models || (r.HoldsModels && r.Adopted)
	}
	pick := func() *Record {
		var best *Record
		for id, r := range m.records {
			if !r.Adopted {
				continue
			}
			if _, ok := m.online[id]; !ok {
				continue
			}
			if best == nil || (r.Internal && !best.Internal) || (r.Internal == best.Internal && r.ID < best.ID) {
				best = r
			}
		}
		return best
	}
	if !primary {
		if r := pick(); r != nil {
			r.Primary = true
		}
	}
	if !models {
		if r := pick(); r != nil {
			r.HoldsModels = true
		}
	}
}

// Run refreshes periodically until ctx ends.
func (m *Manager) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := m.Refresh(ctx); err != nil {
				m.log.Warn("volumes: refresh", "err", err)
			}
		}
	}
}

// ReserveBytes is the larger of the percent and the minimum, or the volume's override.
func ReserveBytes(capacity int64, percent float64, min int64, override *int64) int64 {
	if override != nil {
		return *override
	}
	r := int64(float64(capacity) * percent / 100)
	if r < min {
		r = min
	}
	return r
}

func (m *Manager) viewLocked(r *Record) model.Volume {
	in, online := m.online[r.ID]
	pct, min := m.reserve()
	used, count := m.usage(r.ID)
	v := model.Volume{
		ID: r.ID, Name: r.Name, Kind: "external", Filesystem: r.Filesystem, State: "offline", Adopted: r.Adopted,
		Primary: r.Primary, HoldsModels: r.HoldsModels, Fast: r.Fast, CapacityBytes: r.Capacity,
		RestockUsedBytes: used, ReserveOverrideBytes: r.ReserveOverride, EntryCount: count, Issues: []string{},
	}
	if r.Internal {
		v.Kind = "internal"
	}
	if online {
		mp := in.MountPoint
		v.MountPoint = &mp
		v.State = "online"
		if in.ReadOnly {
			v.State = "readonly"
			v.Issues = append(v.Issues, "readonly")
		}
		v.CapacityBytes, v.FreeBytes = in.Capacity, in.Free
		if c, f, err := Space(in.Root); err == nil && c > 0 {
			v.CapacityBytes, v.FreeBytes = c, f
			if in.Capacity > 0 && in.Free > 0 {
				v.CapacityBytes, v.FreeBytes = in.Capacity, in.Free
			}
		}
		prepared := prepared(in.Root)
		v.Prepared = &prepared
		if !prepared {
			v.Issues = append(v.Issues, "not_prepared")
		}
	}
	switch v.Filesystem {
	case "apfs", "hfs", "":
	default:
		v.Issues = append(v.Issues, "unsupported_filesystem")
	}
	if !v.Fast {
		v.Issues = append(v.Issues, "slow")
	}
	v.ReserveBytes = ReserveBytes(v.CapacityBytes, pct, min, r.ReserveOverride)
	if online && v.FreeBytes < v.ReserveBytes {
		v.Issues = append(v.Issues, "low_space")
	}
	return v
}

func prepared(root string) bool {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return false
	}
	f, err := os.CreateTemp(root, ".probe-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// List returns every known volume: online ones first, then offline ones harbord remembers.
func (m *Manager) List() []model.Volume {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]model.Volume, 0, len(m.records))
	for _, r := range m.records {
		out = append(out, m.viewLocked(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].State == "offline") != (out[j].State == "offline") {
			return out[i].State != "offline"
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == "internal"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Get returns one volume.
func (m *Manager) Get(id string) (model.Volume, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.records[id]
	if !ok {
		return model.Volume{}, false
	}
	return m.viewLocked(r), true
}

// Root returns the SnugHarbor/ folder of an online volume.
func (m *Manager) Root(id string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	in, ok := m.online[id]
	return in.Root, ok
}

// Online reports whether the volume is mounted.
func (m *Manager) Online(id string) bool {
	_, ok := m.Root(id)
	return ok
}

// Space returns the volume's capacity and free bytes.
func (m *Manager) Space(id string) (capacity, free int64, err error) {
	v, ok := m.Get(id)
	if !ok || v.State == "offline" {
		return 0, 0, problem.Conflict("volume_offline", "The volume is not mounted.")
	}
	return v.CapacityBytes, v.FreeBytes, nil
}

// Primary returns the id of the primary volume, where new entries go by default.
func (m *Manager) Primary() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.records {
		if r.Primary && r.Adopted {
			return r.ID
		}
	}
	return ""
}

// ModelsVolume returns the id of the volume that holds the Ollama model store.
func (m *Manager) ModelsVolume() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.records {
		if r.HoldsModels && r.Adopted {
			return r.ID
		}
	}
	return ""
}

// ModelsDir returns the Ollama model store path, or "" when the models volume is offline.
func (m *Manager) ModelsDir() string {
	id := m.ModelsVolume()
	root, ok := m.Root(id)
	if !ok {
		return ""
	}
	return filepath.Join(root, "models")
}

// ReserveFor returns a volume's reserve.
func (m *Manager) ReserveFor(id string) int64 {
	v, _ := m.Get(id)
	return v.ReserveBytes
}

func (m *Manager) update(ctx context.Context, id string, fn func(r *Record) error) (model.Volume, error) {
	m.mu.Lock()
	r, ok := m.records[id]
	if !ok {
		m.mu.Unlock()
		return model.Volume{}, problem.NotFound("No such volume.")
	}
	if err := fn(r); err != nil {
		m.mu.Unlock()
		return model.Volume{}, err
	}
	cp := *r
	m.mu.Unlock()
	m.save(ctx, &cp)
	v, _ := m.Get(id)
	if m.bus != nil {
		m.bus.Publish(events.VolumeChanged, v)
	}
	return v, nil
}

// SetPrimary makes id the primary volume.
func (m *Manager) SetPrimary(ctx context.Context, id string) (model.Volume, error) {
	m.mu.RLock()
	r, ok := m.records[id]
	adopted := ok && r.Adopted
	m.mu.RUnlock()
	if ok && !adopted {
		return model.Volume{}, problem.Conflict("volume_not_prepared", "Adopt the volume before making it primary.")
	}
	v, err := m.update(ctx, id, func(r *Record) error { return nil })
	if err != nil {
		return v, err
	}
	m.mu.Lock()
	var others []*Record
	for oid, o := range m.records {
		if o.Primary != (oid == id) {
			o.Primary = oid == id
			cp := *o
			others = append(others, &cp)
		}
	}
	m.mu.Unlock()
	for _, o := range others {
		m.save(ctx, o)
	}
	v, _ = m.Get(id)
	return v, nil
}

// SetReserveOverride sets or clears (nil) the reserve override.
func (m *Manager) SetReserveOverride(ctx context.Context, id string, bytes *int64) (model.Volume, error) {
	return m.update(ctx, id, func(r *Record) error { r.ReserveOverride = bytes; return nil })
}

// Adopt starts using a prepared volume and returns its inventory, so the caller can import its entries.
func (m *Manager) Adopt(ctx context.Context, id string, primary bool) (*Inventory, model.Volume, error) {
	root, ok := m.Root(id)
	if !ok {
		if _, known := m.Get(id); !known {
			return nil, model.Volume{}, problem.NotFound("No such volume.")
		}
		return nil, model.Volume{}, problem.Conflict("volume_offline", "The volume is not mounted.")
	}
	if !prepared(root) {
		return nil, model.Volume{}, problem.Conflict("volume_not_prepared", "harbor-helper has not prepared the volume yet.")
	}
	man, err := EnsureInventory(root, id)
	if err != nil {
		return nil, model.Volume{}, err
	}
	v, err := m.update(ctx, id, func(r *Record) error { r.Adopted = true; return nil })
	if err != nil {
		return nil, v, err
	}
	m.mu.Lock()
	m.ensureDefaultsLocked()
	m.mu.Unlock()
	if primary {
		v, err = m.SetPrimary(ctx, id)
	}
	return man, v, err
}

// Release stops using a volume. It must hold no entries.
func (m *Manager) Release(ctx context.Context, id string) (model.Volume, error) {
	v, ok := m.Get(id)
	if !ok {
		return v, problem.NotFound("No such volume.")
	}
	if v.EntryCount > 0 {
		return v, problem.Conflict("volume_in_use", "The volume still holds stock entries.")
	}
	return m.update(ctx, id, func(r *Record) error {
		r.Adopted, r.Primary, r.HoldsModels = false, false, false
		return nil
	})
}

// ErrNoVolume is returned when no adopted volume is online.
var ErrNoVolume = errors.New("no stockpile volume is available")
