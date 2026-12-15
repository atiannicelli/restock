package volumes

import (
	"context"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// InternalRoot is where the internal disk keeps its SnugHarbor/ folder. The system volume is sealed, so the folder lives
// on the Data volume at a path that is visible from /.
const InternalRoot = "/Users/Shared/SnugHarbor"

// Info is a discovered volume.
type Info struct {
	ID         string
	Name       string
	MountPoint string
	// Root is the volume's SnugHarbor/ folder.
	Root       string
	Internal   bool
	Filesystem string
	ReadOnly   bool
	Capacity   int64
	Free       int64
	// Adopted is true when Root exists with a inventory.
	Adopted bool
	// Solid is true for SSDs (fast); false for spinning disks or unknown.
	Solid bool
}

// Space returns the capacity and free bytes of the filesystem holding path.
func Space(path string) (capacity, free int64, err error) {
	var st unix.Statfs_t
	for p := path; ; p = filepath.Dir(p) {
		if err = unix.Statfs(p, &st); err == nil {
			break
		}
		if p == "/" || p == "." {
			return 0, 0, err
		}
	}
	bs := int64(st.Bsize)
	return int64(st.Blocks) * bs, int64(st.Bavail) * bs, nil
}

// Discoverer lists the volumes harbord can use.
type Discoverer interface {
	Discover(ctx context.Context) ([]Info, error)
}

// DevDiscoverer treats each stockpile directory as a volume (dev mode and tests). The directory itself is the
// SnugHarbor/ root.
type DevDiscoverer struct {
	Dirs []string
	// Capacity and Free override measured space when set (tests).
	Capacity, Free int64
}

func (d *DevDiscoverer) Discover(ctx context.Context) ([]Info, error) {
	var out []Info
	for i, dir := range d.Dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		m, err := EnsureInventory(dir, "")
		if err != nil {
			return nil, err
		}
		capacity, free, err := Space(dir)
		if err != nil {
			return nil, err
		}
		if d.Capacity > 0 {
			capacity = d.Capacity
		}
		if d.Free > 0 {
			free = d.Free
		}
		name := filepath.Base(filepath.Dir(dir)) + "/" + filepath.Base(dir)
		out = append(out, Info{
			ID: m.VolumeID, Name: name, MountPoint: dir, Root: dir, Internal: i == 0, Filesystem: Filesystem(dir),
			Capacity: capacity, Free: free, Adopted: true, Solid: true,
		})
	}
	return out, nil
}
