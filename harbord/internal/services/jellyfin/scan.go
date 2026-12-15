package jellyfin

import (
	"context"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// folderFiles sums up the visible files in a media folder, so harbord can tell when files are added and when a copy
// has finished.
type folderFiles struct {
	files  int
	bytes  int64
	latest int64
}

func readFolderFiles(dir string) folderFiles {
	var out folderFiles
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p != dir && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out.files++
		out.bytes += info.Size()
		out.latest = max(out.latest, info.ModTime().UnixNano())
		return nil
	})
	return out
}

// scanNewFiles asks Jellyfin to scan its libraries when files land in the folder of a Snug Harbor library Jellyfin has
// found nothing in. Jellyfin only watches the folders of libraries it has found media in, so without this the first
// films or albums someone adds would only appear after its scheduled scan. The scan also makes Jellyfin start
// watching the folder. harbord waits until the folder has stopped changing for a round, so it doesn't scan a copy
// half-done, and asks once for each set of files, so files Jellyfin can't use don't cause a scan every round.
//
// Only Run's goroutine calls it.
func (s *Service) scanNewFiles(ctx context.Context) {
	st := s.state(ctx)
	media, ok := s.MediaDir()
	if !ok || st.APIKey == "" || st.SetupAt == nil {
		return
	}
	have, err := s.virtualFolders(ctx, st.APIKey)
	if err != nil {
		return
	}
	asked := map[string]folderFiles{}
	for _, lib := range libraries {
		dir := filepath.Join(media, lib.Folder)
		i := slices.IndexFunc(have, func(f virtualFolder) bool { return slices.Contains(f.Locations, dir) })
		if i < 0 || s.hasItems(ctx, st.APIKey, have[i].SupplyID) {
			delete(s.filesSeen, dir)
			continue
		}
		now := readFolderFiles(dir)
		last, seen := s.filesSeen[dir]
		s.filesSeen[dir] = now
		if now.files > 0 && seen && now == last && s.filesAsked[dir] != now {
			asked[dir] = now
		}
	}
	if len(asked) == 0 {
		return
	}
	s.log.Info("jellyfin: scanning for files added to an empty library", "folders", len(asked))
	if err := s.call(ctx, http.MethodPost, "/Library/Refresh", nil, st.APIKey, nil, nil); err != nil {
		s.log.Warn("jellyfin: scan the libraries", "err", err)
		return
	}
	for dir, f := range asked {
		s.filesAsked[dir] = f
	}
}

// hasItems reports whether Jellyfin has found anything in a library. It reports true if Jellyfin can't say, so the
// library is left alone.
func (s *Service) hasItems(ctx context.Context, key, libraryID string) bool {
	var out struct {
		TotalRecordCount int `json:"TotalRecordCount"`
	}
	q := url.Values{"ParentId": {libraryID}, "Recursive": {"true"}, "Limit": {"0"}}
	if err := s.call(ctx, http.MethodGet, "/Items", q, key, nil, &out); err != nil {
		return true
	}
	return out.TotalRecordCount > 0
}
