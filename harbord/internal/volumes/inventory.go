// Package volumes discovers stockpile volumes, measures their space and reads and writes each volume's
// SnugHarbor/stockpile.json inventory.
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

// InventoryEntry describes one stock entry on a volume, so the volume can be adopted by another Mac.
type InventoryEntry struct {
	StockID     string           `json:"stock_id"`
	ItemID      string           `json:"item_id"`
	Variant     string           `json:"variant"`
	Params      map[string]any   `json:"params"`
	Version     string           `json:"version"`
	Path        string           `json:"path"` // relative to the volume's SnugHarbor/ folder
	Files       []InventoryFile  `json:"files"`
	Bytes       int64            `json:"bytes"`
	Licence     InventoryLicence `json:"licence"`
	ActivatedAt time.Time        `json:"activated_at"`
}

type InventoryFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
}

type InventoryLicence struct {
	SPDX string `json:"spdx"`
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// Inventory is <volume>/SnugHarbor/stockpile.json.
type Inventory struct {
	SchemaVersion int                       `json:"schema_version"`
	VolumeID      string                    `json:"volume_id"`
	CreatedAt     time.Time                 `json:"created_at"`
	UpdatedAt     time.Time                 `json:"updated_at"`
	Entries       map[string]InventoryEntry `json:"entries"`
}

// InventoryPath returns the inventory path for a SnugHarbor/ root.
func InventoryPath(root string) string { return filepath.Join(root, "stockpile.json") }

// ReadInventory reads a inventory, returning os.ErrNotExist when there is none.
func ReadInventory(root string) (*Inventory, error) {
	b, err := os.ReadFile(InventoryPath(root))
	if err != nil {
		return nil, err
	}
	var m Inventory
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", InventoryPath(root), err)
	}
	if m.Entries == nil {
		m.Entries = map[string]InventoryEntry{}
	}
	return &m, nil
}

// WriteInventory writes a inventory atomically.
func WriteInventory(root string, m *Inventory) error {
	m.UpdatedAt = time.Now().UTC()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := InventoryPath(root) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, InventoryPath(root))
}

// EnsureInventory reads the inventory under root, creating it with id (or a new UUID if id is empty) when missing.
func EnsureInventory(root, id string) (*Inventory, error) {
	m, err := ReadInventory(root)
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
	m = &Inventory{SchemaVersion: 1, VolumeID: id, CreatedAt: now, Entries: map[string]InventoryEntry{}}
	return m, WriteInventory(root, m)
}

// NewUUID returns a random (version 4) UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var inventoryLocks sync.Map // root -> *sync.Mutex

// UpdateInventory applies fn to the inventory under root and writes it back, serialising concurrent updates of the
// same volume within the process. The inventory is created if missing.
func UpdateInventory(root string, fn func(m *Inventory) error) error {
	mu, _ := inventoryLocks.LoadOrStore(root, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	m, err := EnsureInventory(root, "")
	if err != nil {
		return err
	}
	if err := fn(m); err != nil {
		return err
	}
	return WriteInventory(root, m)
}
