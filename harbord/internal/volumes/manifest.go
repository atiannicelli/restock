// Package volumes discovers stockpile volumes, measures their space and reads and writes each volume's
// SnugHarbor/stockpile.json manifest.
package volumes

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ManifestEntry describes one stock entry on a volume, so the volume can be adopted by another Mac.
type ManifestEntry struct {
	StockID     string          `json:"stock_id"`
	ItemID      string          `json:"item_id"`
	Variant     string          `json:"variant"`
	Params      map[string]any  `json:"params"`
	Version     string          `json:"version"`
	Path        string          `json:"path"` // relative to the volume's SnugHarbor/ folder
	Files       []ManifestFile  `json:"files"`
	Bytes       int64           `json:"bytes"`
	Licence     ManifestLicence `json:"licence"`
	ActivatedAt time.Time       `json:"activated_at"`
}

type ManifestFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
}

type ManifestLicence struct {
	SPDX string `json:"spdx"`
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// Manifest is <volume>/SnugHarbor/stockpile.json.
type Manifest struct {
	SchemaVersion int                      `json:"schema_version"`
	VolumeID      string                   `json:"volume_id"`
	CreatedAt     time.Time                `json:"created_at"`
	UpdatedAt     time.Time                `json:"updated_at"`
	Entries       map[string]ManifestEntry `json:"entries"`
}

// ManifestPath returns the manifest path for a SnugHarbor/ root.
func ManifestPath(root string) string { return filepath.Join(root, "stockpile.json") }

// ReadManifest reads a manifest, returning os.ErrNotExist when there is none.
func ReadManifest(root string) (*Manifest, error) {
	b, err := os.ReadFile(ManifestPath(root))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestPath(root), err)
	}
	if m.Entries == nil {
		m.Entries = map[string]ManifestEntry{}
	}
	return &m, nil
}

// WriteManifest writes a manifest atomically.
func WriteManifest(root string, m *Manifest) error {
	m.UpdatedAt = time.Now().UTC()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := ManifestPath(root) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, ManifestPath(root))
}

// EnsureManifest reads the manifest under root, creating it with id (or a new UUID if id is empty) when missing.
func EnsureManifest(root, id string) (*Manifest, error) {
	m, err := ReadManifest(root)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if id == "" {
		id = NewUUID()
	}
	now := time.Now().UTC()
	m = &Manifest{SchemaVersion: 1, VolumeID: id, CreatedAt: now, Entries: map[string]ManifestEntry{}}
	return m, WriteManifest(root, m)
}

// NewUUID returns a random (version 4) UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var manifestLocks sync.Map // root -> *sync.Mutex

// UpdateManifest applies fn to the manifest under root and writes it back, serialising concurrent updates of the
// same volume within the process. The manifest is created if missing.
func UpdateManifest(root string, fn func(m *Manifest) error) error {
	mu, _ := manifestLocks.LoadOrStore(root, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	m, err := EnsureManifest(root, "")
	if err != nil {
		return err
	}
	if err := fn(m); err != nil {
		return err
	}
	return WriteManifest(root, m)
}
