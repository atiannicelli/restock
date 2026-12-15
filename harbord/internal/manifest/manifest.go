package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"aead.dev/minisign"
	"gopkg.in/yaml.v3"
)

// MergePatch applies an RFC 7396 JSON Merge Patch to target.
func MergePatch(target, patch json.RawMessage) (json.RawMessage, error) {
	var t, p any
	if len(target) > 0 {
		if err := json.Unmarshal(target, &t); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(patch, &p); err != nil {
		return nil, err
	}
	return json.Marshal(mergeValue(t, p))
}

func mergeValue(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	} else {
		c := make(map[string]any, len(tm))
		for k, v := range tm {
			c[k] = v
		}
		tm = c
	}
	for k, v := range pm {
		if v == nil {
			delete(tm, k)
		} else {
			tm[k] = mergeValue(tm[k], v)
		}
	}
	return tm
}

// yamlToJSON decodes YAML and re-encodes it as JSON.
func yamlToJSON(b []byte) ([]byte, error) {
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// LoadDir builds a manifest from a repository catalog/ directory (supplies/*.yaml and loadouts/*.yaml). The version is the
// newest file modification time.
func LoadDir(dir string) (File, error) {
	f := File{SchemaVersion: 1, Supplies: []Supply{}, Loadouts: []Loadout{}}
	var newest time.Time
	load := func(sub string, each func(string, []byte) error) error {
		paths, err := filepath.Glob(filepath.Join(dir, sub, "*.yaml"))
		if err != nil {
			return err
		}
		sort.Strings(paths)
		for _, p := range paths {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if st, err := os.Stat(p); err == nil && st.ModTime().After(newest) {
				newest = st.ModTime()
			}
			j, err := yamlToJSON(b)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			if err := each(p, j); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		return nil
	}
	if err := load("items", func(_ string, j []byte) error {
		var it Supply
		if err := json.Unmarshal(j, &it); err != nil {
			return err
		}
		f.Supplies = append(f.Supplies, it)
		return nil
	}); err != nil {
		return f, err
	}
	if err := load("kits", func(_ string, j []byte) error {
		var k Loadout
		if err := json.Unmarshal(j, &k); err != nil {
			return err
		}
		f.Loadouts = append(f.Loadouts, k)
		return nil
	}); err != nil {
		return f, err
	}
	if len(f.Supplies) == 0 {
		return f, fmt.Errorf("no supplies in %s", filepath.Join(dir, "items"))
	}
	if newest.IsZero() {
		newest = time.Now()
	}
	f.BuiltAt = newest.UTC().Truncate(time.Second)
	f.Version = f.BuiltAt.Format(VersionLayout)
	return f, nil
}

// ParseFile decodes catalog.json.
func ParseFile(b []byte) (File, error) {
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return f, err
	}
	if f.SchemaVersion != 1 {
		return f, fmt.Errorf("unsupported manifest schema_version %d", f.SchemaVersion)
	}
	if _, err := time.Parse(VersionLayout, f.Version); err != nil {
		return f, fmt.Errorf("bad manifest version %q", f.Version)
	}
	return f, nil
}

// ParseRegions decodes regions.json.
func ParseRegions(b []byte) (RegionsFile, error) {
	var r RegionsFile
	err := json.Unmarshal(b, &r)
	return r, err
}

// Verify checks a minisign signature over data with the public key (base64, with or without the comment line).
func Verify(pubKey string, data, sig []byte) error {
	if pubKey == "" {
		return errors.New("no manifest public key configured")
	}
	var pk minisign.PublicKey
	if err := pk.UnmarshalText([]byte(strings.TrimSpace(pubKey))); err != nil {
		return err
	}
	if !minisign.Verify(pk, data, sig) {
		return errors.New("manifest signature does not verify")
	}
	return nil
}

// Newer reports whether version a is newer than b. Versions are UTC timestamps in VersionLayout, so they compare
// as strings.
func Newer(a, b string) bool { return a > b }

// Store holds the current manifest and keeps the last good synced copy on disk.
type Store struct {
	Dir        string // <state>/manifest
	PublicKey  string
	BundledDir string
	LocalDir   string
	Client     *http.Client

	mu       sync.RWMutex
	snap     *Snapshot
	custom   []Supply
	merged   *Snapshot
	lastSync SyncState
}

// SyncState is the outcome of the most recent sync.
type SyncState struct {
	At     *time.Time `json:"at"`
	Result string     `json:"result"` // updated | not_modified | failed | ""
	Error  error      `json:"-"`
}

// Load picks the newest verified manifest from the synced copy and the bundled copy, or the local YAML directory.
func (s *Store) Load() error {
	if s.LocalDir != "" {
		f, err := LoadDir(s.LocalDir)
		if err != nil {
			return err
		}
		regions := []RegionEntry{}
		if b, err := os.ReadFile(filepath.Join(s.LocalDir, "regions.json")); err == nil {
			if r, err := ParseRegions(b); err == nil {
				regions = r.Regions
			}
		}
		s.set(NewSnapshot(f, regions, "bundled"))
		return nil
	}
	var best *Snapshot
	for _, c := range []struct{ dir, source string }{{s.Dir, "synced"}, {s.BundledDir, "bundled"}} {
		if c.dir == "" {
			continue
		}
		snap, err := s.loadSigned(c.dir, c.source)
		if err != nil {
			continue
		}
		if best == nil || Newer(snap.Version(), best.Version()) {
			best = snap
		}
	}
	if best == nil {
		return errors.New("no verified manifest found")
	}
	s.set(best)
	return nil
}

func (s *Store) loadSigned(dir, source string) (*Snapshot, error) {
	data, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "catalog.json.minisig"))
	if err != nil {
		return nil, err
	}
	if err := Verify(s.PublicKey, data, sig); err != nil {
		return nil, err
	}
	f, err := ParseFile(data)
	if err != nil {
		return nil, err
	}
	regions := []RegionEntry{}
	if rb, err := os.ReadFile(filepath.Join(dir, "regions.json")); err == nil {
		if rs, err := os.ReadFile(filepath.Join(dir, "regions.json.minisig")); err == nil && Verify(s.PublicKey, rb, rs) == nil {
			if r, err := ParseRegions(rb); err == nil {
				regions = r.Regions
			}
		}
	}
	return NewSnapshot(f, regions, source), nil
}

func (s *Store) set(snap *Snapshot) {
	s.mu.Lock()
	s.snap = snap
	s.merged = nil
	s.mu.Unlock()
}

// Snapshot returns the current manifest, including custom cargo.
func (s *Store) Snapshot() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap == nil {
		s.snap = NewSnapshot(File{SchemaVersion: 1, Supplies: []Supply{}, Loadouts: []Loadout{}}, nil, "bundled")
	}
	if len(s.custom) == 0 {
		return s.snap
	}
	if s.merged == nil {
		s.merged = s.snap.WithCustom(s.custom)
	}
	return s.merged
}

// SetCustom replaces the custom cargo merged into snapshots.
func (s *Store) SetCustom(supplies []Supply) {
	s.mu.Lock()
	s.custom = supplies
	s.merged = nil
	s.mu.Unlock()
}

func (s *Store) LastSync() SyncState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastSync
}

// ErrUnreachable wraps fetch failures.
type ErrUnreachable struct{ Err error }

func (e *ErrUnreachable) Error() string { return "manifest host unreachable: " + e.Err.Error() }
func (e *ErrUnreachable) Unwrap() error { return e.Err }

// Sync fetches catalog.json and regions.json from baseURL, verifies them, and installs them if newer. It returns
// "updated" or "not_modified" and the ids of supplies that changed or were removed.
func (s *Store) Sync(ctx context.Context, baseURL string) (result string, changed []string, err error) {
	defer func() {
		t := time.Now().UTC()
		s.mu.Lock()
		s.lastSync = SyncState{At: &t, Result: result, Error: err}
		if err != nil {
			s.lastSync.Result = "failed"
		}
		s.mu.Unlock()
	}()
	if !strings.HasSuffix(baseURL, "/") {
		baseURL += "/"
	}
	fetch := func(name string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+name, nil)
		if err != nil {
			return nil, err
		}
		c := s.Client
		if c == nil {
			c = http.DefaultClient
		}
		resp, err := c.Do(req)
		if err != nil {
			return nil, &ErrUnreachable{err}
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, &ErrUnreachable{fmt.Errorf("GET %s: %s", name, resp.Status)}
		}
		return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	}
	data, err := fetch("catalog.json")
	if err != nil {
		return "", nil, err
	}
	sig, err := fetch("catalog.json.minisig")
	if err != nil {
		return "", nil, err
	}
	if err := Verify(s.PublicKey, data, sig); err != nil {
		return "", nil, err
	}
	f, err := ParseFile(data)
	if err != nil {
		return "", nil, err
	}
	s.mu.RLock()
	cur := s.snap
	s.mu.RUnlock()
	if cur != nil && cur.Version() != "" && !Newer(f.Version, cur.Version()) {
		if f.Version == cur.Version() {
			return "not_modified", nil, nil
		}
		return "", nil, fmt.Errorf("refusing manifest %s: older than %s", f.Version, cur.Version())
	}
	var regions []byte
	var regionsSig []byte
	regionList := []RegionEntry{}
	if rb, err := fetch("regions.json"); err == nil {
		if rs, err := fetch("regions.json.minisig"); err == nil && Verify(s.PublicKey, rb, rs) == nil {
			if r, err := ParseRegions(rb); err == nil {
				regions, regionsSig, regionList = rb, rs, r.Regions
			}
		}
	}
	if len(regionList) == 0 && cur != nil {
		regionList = cur.Regions
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return "", nil, err
	}
	write := func(name string, b []byte) error {
		tmp := filepath.Join(s.Dir, name+".tmp")
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(s.Dir, name))
	}
	if err := write("catalog.json.minisig", sig); err != nil {
		return "", nil, err
	}
	if err := write("catalog.json", data); err != nil {
		return "", nil, err
	}
	if regions != nil {
		_ = write("regions.json.minisig", regionsSig)
		_ = write("regions.json", regions)
	}
	next := NewSnapshot(f, regionList, "synced")
	changed = Diff(cur, next)
	s.set(next)
	return "updated", changed, nil
}

// Diff returns the ids of supplies that changed between two manifests or were removed from the second.
func Diff(a, b *Snapshot) []string {
	if a == nil {
		return nil
	}
	var out []string
	for _, it := range a.Supplies() {
		nb, ok := b.Supply(it.ID)
		if !ok {
			out = append(out, it.ID)
			continue
		}
		ja, _ := json.Marshal(it)
		jb, _ := json.Marshal(nb)
		if !bytes.Equal(ja, jb) {
			out = append(out, it.ID)
		}
	}
	return out
}
