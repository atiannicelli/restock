package volumes

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// InternalRoot is where the internal disk keeps its Restock/ folder. The system volume is sealed, so the folder lives
// on the Data volume at a path that is visible from /.
const InternalRoot = "/Users/Shared/Restock"

// Info is a discovered volume.
type Info struct {
	ID         string
	Name       string
	MountPoint string
	// Root is the volume's Restock/ folder.
	Root       string
	Internal   bool
	Filesystem string
	ReadOnly   bool
	Capacity   int64
	Free       int64
	// Adopted is true when Root exists with a manifest.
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

// Filesystem returns the filesystem type name of path (apfs, hfs, exfat, msdos, ...).
func Filesystem(path string) string {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return "unknown"
	}
	return unix.ByteSliceToString(st.Fstypename[:])
}

// Discoverer lists the volumes restockd can use.
type Discoverer interface {
	Discover(ctx context.Context) ([]Info, error)
}

// DevDiscoverer treats each stockpile directory as a volume (dev mode and tests). The directory itself is the
// Restock/ root.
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
		m, err := EnsureManifest(dir, "")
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

// SystemDiscoverer lists the internal Data volume and the local volumes mounted under /Volumes.
type SystemDiscoverer struct {
	mu    sync.Mutex
	cache map[string]diskInfo // by mount point
}

type diskInfo struct {
	uuid     string
	name     string
	internal bool
	solid    bool
}

func (s *SystemDiscoverer) Discover(ctx context.Context) ([]Info, error) {
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	buf := make([]unix.Statfs_t, n)
	if _, err := unix.Getfsstat(buf, unix.MNT_NOWAIT); err != nil {
		return nil, err
	}
	var out []Info
	for _, st := range buf {
		mnt := unix.ByteSliceToString(st.Mntonname[:])
		fs := unix.ByteSliceToString(st.Fstypename[:])
		if st.Flags&unix.MNT_LOCAL == 0 {
			continue
		}
		var root string
		switch {
		case mnt == "/System/Volumes/Data":
			root = InternalRoot
		case strings.HasPrefix(mnt, "/Volumes/") && strings.Count(mnt, "/") == 2:
			root = filepath.Join(mnt, "Restock")
		default:
			continue
		}
		if fs == "autofs" || fs == "devfs" || fs == "nullfs" {
			continue
		}
		di := s.diskInfo(ctx, mnt)
		bs := int64(st.Bsize)
		info := Info{
			ID: di.uuid, Name: di.name, MountPoint: mnt, Root: root, Internal: di.internal || mnt == "/System/Volumes/Data",
			Filesystem: fs, ReadOnly: st.Flags&unix.MNT_RDONLY != 0, Capacity: int64(st.Blocks) * bs,
			Free: int64(st.Bavail) * bs, Solid: di.solid,
		}
		if mnt == "/System/Volumes/Data" {
			info.MountPoint = "/"
		}
		if m, err := ReadManifest(root); err == nil {
			info.Adopted = true
			if m.VolumeID != "" {
				info.ID = m.VolumeID
			}
		}
		if info.ID == "" {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Internal != out[j].Internal {
			return out[i].Internal
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *SystemDiscoverer) diskInfo(ctx context.Context, mnt string) diskInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = map[string]diskInfo{}
	}
	if di, ok := s.cache[mnt]; ok {
		return di
	}
	di := diskInfo{name: filepath.Base(mnt)}
	if mnt == "/System/Volumes/Data" {
		di.name = "Macintosh HD"
	}
	out, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", mnt).Output()
	if err == nil {
		p := parsePlist(out)
		di.uuid = strings.ToLower(p["VolumeUUID"])
		if v := p["VolumeName"]; v != "" && mnt != "/System/Volumes/Data" {
			di.name = v
		}
		di.internal = p["Internal"] == "true"
		di.solid = p["SolidState"] == "true"
	}
	s.cache[mnt] = di
	return di
}

// parsePlist extracts top-level string, integer and boolean values from an XML property list.
func parsePlist(b []byte) map[string]string {
	out := map[string]string{}
	dec := xml.NewDecoder(bytes.NewReader(b))
	depth := 0
	key := ""
	for {
		t, err := dec.Token()
		if err != nil {
			return out
		}
		switch t := t.(type) {
		case xml.StartElement:
			depth++
			if depth != 3 {
				continue
			}
			switch t.Name.Local {
			case "key":
				var s string
				_ = dec.DecodeElement(&s, &t)
				depth--
				key = s
			case "string", "integer":
				var s string
				_ = dec.DecodeElement(&s, &t)
				depth--
				if key != "" {
					out[key] = s
				}
				key = ""
			case "true", "false":
				if key != "" {
					out[key] = t.Name.Local
				}
				key = ""
			default:
				key = ""
			}
		case xml.EndElement:
			depth--
		}
	}
}
