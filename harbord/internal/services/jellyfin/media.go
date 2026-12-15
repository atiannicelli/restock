package jellyfin

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// adminACL lets members of the admin group add, rename and delete files in the media folders from Finder. It is
// inherited by everything created inside.
const adminACL = "group:admin allow list,add_file,search,add_subdirectory,delete_child,readattr,writeattr," +
	"readextattr,writeextattr,readsecurity,file_inherit,directory_inherit"

// ensureMediaFolders creates the media folders on the media drive. Folders it creates get the admin ACL; existing
// folders are left as the admin set them. It reports whether it created any.
func (s *Service) ensureMediaFolders(ctx context.Context, media string) (bool, error) {
	created := false
	for _, d := range append([]string{media}, folderPaths(media)...) {
		if dirExists(d) {
			continue
		}
		if err := os.Mkdir(d, 0o775); err != nil && !os.IsExist(err) {
			return created, err
		}
		created = true
		_ = os.Chmod(d, 0o775)
		if out, err := s.run(ctx, "/bin/chmod", "+a", adminACL, d); err != nil {
			s.log.Info("jellyfin: couldn't add the admin ACL; admins may need to authenticate to add files",
				"dir", d, "err", err, "out", string(out))
		}
	}
	return created, nil
}

func folderPaths(media string) []string {
	out := make([]string, 0, len(libraries))
	for _, l := range libraries {
		out = append(out, filepath.Join(media, l.Folder))
	}
	return out
}

type usageCache struct {
	at      time.Time
	dir     string
	bytes   int64
	files   int
	running bool
}

// mediaUsage returns the size of the media folders, counted in the background at most every ten minutes. ok is
// false until the first count finishes.
func (s *Service) mediaUsage(media string) (bytes int64, files int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.usage
	if u.dir == media && !u.at.IsZero() {
		bytes, files, ok = u.bytes, u.files, true
	}
	if !u.running && (u.dir != media || s.now().Sub(u.at) > 10*time.Minute) {
		s.usage.running = true
		go s.countUsage(media)
	}
	return bytes, files, ok
}

func (s *Service) countUsage(media string) {
	var total int64
	n := 0
	_ = filepath.WalkDir(media, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
				n++
			}
		}
		return nil
	})
	s.mu.Lock()
	s.usage = usageCache{at: s.now(), dir: media, bytes: total, files: n}
	s.mu.Unlock()
}

// Status is the media server as Settings › Media shows it (admin GET /media).
type Status struct {
	State       string  `json:"state"`
	StateReason *string `json:"state_reason"`
	StockID     *string `json:"stock_id"`
	Version     *string `json:"version"`
	// Path is where the gateway serves Jellyfin.
	Path string `json:"path"`
	// ServerURLs are the addresses to enter in the Jellyfin apps, the Bonjour name first.
	ServerURLs  []string       `json:"server_urls"`
	Drive       *Drive         `json:"drive"`
	Folders     []Folder       `json:"folders"`
	Setup       SetupStatus    `json:"setup"`
	Upgrade     UpgradeStatus  `json:"upgrade"`
	Backup      *BackupStatus  `json:"backup"`
	TimeMachine *TimeMachine   `json:"time_machine"`
	Libraries   []LibraryCount `json:"libraries"`
}

// Drive is the media drive: the volume Jellyfin is stocked on.
type Drive struct {
	VolumeID      string `json:"volume_id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Online        bool   `json:"online"`
	CapacityBytes int64  `json:"capacity_bytes"`
	FreeBytes     int64  `json:"free_bytes"`
	// MediaBytes and MediaFiles are the size of the media folders, nil until counted.
	MediaBytes *int64 `json:"media_bytes"`
	MediaFiles *int   `json:"media_files"`
}

// Folder is one media folder and the library that reads it.
type Folder struct {
	Library string `json:"library"`
	Path    string `json:"path"`
}

// SetupStatus is how far Snug Harbor got with Jellyfin's setup.
type SetupStatus struct {
	Done          bool       `json:"done"`
	At            *time.Time `json:"at"`
	Error         *string    `json:"error"`
	AdminUser     *string    `json:"admin_user"`
	HouseholdUser *string    `json:"household_user"`
}

// UpgradeStatus is a version change waiting for the admin, or a rollback in effect.
type UpgradeStatus struct {
	Pending    *Pending    `json:"pending"`
	RolledBack *RolledBack `json:"rolled_back"`
}

type Pending struct {
	From  string    `json:"from"`
	To    string    `json:"to"`
	Since time.Time `json:"since"`
}

type RolledBack struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

// BackupStatus is the copy of Jellyfin's data taken before the last version switch.
type BackupStatus struct {
	Version     string    `json:"version"`
	At          time.Time `json:"at"`
	CanRollBack bool      `json:"can_roll_back"`
}

// LibraryCount is one Jellyfin library and how many titles it has.
type LibraryCount struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	ItemCount int    `json:"item_count"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Status returns the media server's status.
func (s *Service) Status(ctx context.Context) Status {
	s.mu.Lock()
	srv, setupErr := s.server, s.setupErr
	s.mu.Unlock()
	st := s.state(ctx)
	ps := s.proc.Status()
	state := ps.State
	out := Status{State: state, StateReason: ps.StateReason, Path: basePath + "/", ServerURLs: s.ServerURLs(),
		Folders: []Folder{}, Libraries: []LibraryCount{}}
	if srv != nil {
		out.StockID = strp(srv.stockID)
		out.Version = strp(srv.version)
		if rb := st.RolledBack; rb != nil {
			out.Version = strp(rb.To)
		}
		if v, ok := s.volume(srv.volumeID); ok {
			d := &Drive{VolumeID: v.ID, Name: v.Name, Kind: v.Kind, Online: v.State != "offline",
				CapacityBytes: v.CapacityBytes, FreeBytes: v.FreeBytes}
			if media, ok := s.MediaDir(); ok {
				for _, l := range libraries {
					out.Folders = append(out.Folders, Folder{Library: l.Name, Path: filepath.Join(media, l.Folder)})
				}
				if b, n, ok := s.mediaUsage(media); ok {
					d.MediaBytes, d.MediaFiles = &b, &n
				}
			}
			out.Drive = d
		}
	}
	out.Setup = SetupStatus{Done: st.SetupAt != nil && setupErr == "", At: st.SetupAt, Error: strp(setupErr),
		AdminUser: strp(st.AdminUser)}
	if st.HouseholdID != "" {
		out.Setup.HouseholdUser = strp(householdName)
	}
	if p := st.Pending; p != nil {
		out.Upgrade.Pending = &Pending{From: p.From, To: p.To, Since: p.Since}
	}
	if rb := st.RolledBack; rb != nil {
		out.Upgrade.RolledBack = &RolledBack{From: rb.From, To: rb.To, At: rb.At}
	}
	if b := st.Backup; b != nil {
		_, _, can := s.backupServer(b.Version)
		can = can && st.RolledBack == nil && srv != nil && srv.version != b.Version
		out.Backup = &BackupStatus{Version: b.Version, At: b.At, CanRollBack: can}
	}
	if srv != nil {
		tm := s.TimeMachineStatus(ctx)
		out.TimeMachine = &tm
	}
	if state == supervisor.Running && st.APIKey != "" {
		out.Libraries = s.libraryCounts(ctx, st.APIKey)
	}
	return out
}

// ServerURLs returns the addresses to enter in the Jellyfin apps, such as http://harbor.local/media.
func (s *Service) ServerURLs() []string {
	out := []string{}
	if s.lanURLs == nil {
		return out
	}
	for _, u := range s.lanURLs() {
		out = append(out, strings.TrimRight(u, "/")+basePath)
	}
	return out
}

// libraryCounts lists Jellyfin's libraries with their title counts, for the admin and the portal.
func (s *Service) libraryCounts(ctx context.Context, key string) []LibraryCount {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := []LibraryCount{}
	fs, err := s.virtualFolders(ctx, key)
	if err != nil {
		return out
	}
	for _, f := range fs {
		out = append(out, LibraryCount{ID: f.ItemID, Name: f.Name, Kind: f.CollectionType, ItemCount: s.itemCount(ctx, key, f.ItemID)})
	}
	return out
}

// Libraries lists Jellyfin's libraries for the portal, or nil while Jellyfin isn't running or set up.
func (s *Service) Libraries(ctx context.Context) []LibraryCount {
	st := s.state(ctx)
	if s.proc.State() != supervisor.Running || st.APIKey == "" {
		return nil
	}
	return s.libraryCounts(ctx, st.APIKey)
}

// Running reports whether Jellyfin is up.
func (s *Service) Running() bool { return s.proc.State() == supervisor.Running }

// Stocked reports whether the Jellyfin server is stocked.
func (s *Service) Stocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.server != nil
}

// AdminCredentials returns the Jellyfin administrator account Snug Harbor created, for the Mac app to keep in the
// admin's Keychain.
func (s *Service) AdminCredentials(ctx context.Context) (user, password string, ok bool) {
	st := s.state(ctx)
	return st.AdminUser, st.AdminPassword, st.AdminPassword != ""
}
