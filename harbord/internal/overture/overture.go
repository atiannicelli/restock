// Package overture finds Overture Maps releases from the public STAC catalog.
package overture

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

const (
	STACRoot  = "https://stac.overturemaps.org/catalog.json"
	TilesBase = "https://tiles.overturemaps.org"
	S3Bucket  = "overturemaps-us-west-2"
)

type stacLink struct {
	Rel    string `json:"rel"`
	Href   string `json:"href"`
	Title  string `json:"title"`
	Latest bool   `json:"latest"`
}

type stacCatalog struct {
	ID     string     `json:"id"`
	Latest string     `json:"latest"`
	Links  []stacLink `json:"links"`
}

// Releases returns the published releases, newest first, and the one the catalog marks as latest.
func Releases(ctx context.Context, client *http.Client, root string) (all []string, latest string, err error) {
	if root == "" {
		root = STACRoot
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("overture stac: %s", resp.Status)
	}
	var c stacCatalog
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&c); err != nil {
		return nil, "", fmt.Errorf("overture stac: %w", err)
	}
	for _, l := range c.Links {
		if l.Rel != "child" {
			continue
		}
		id := releaseFromHref(l.Href)
		if id == "" {
			continue
		}
		all = append(all, id)
		if l.Latest {
			latest = id
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(all)))
	if c.Latest != "" {
		latest = c.Latest
	}
	if latest == "" && len(all) > 0 {
		latest = all[0]
	}
	if latest == "" {
		return nil, "", fmt.Errorf("overture stac: no releases listed")
	}
	return all, latest, nil
}

// Resolve turns a configured release ("latest" or a pinned id such as "2026-11-18.0") into a release id.
func Resolve(ctx context.Context, client *http.Client, root, release string) (string, error) {
	if release != "" && release != "latest" {
		return release, nil
	}
	_, latest, err := Releases(ctx, client, root)
	return latest, err
}

// TilesURL is the global PMTiles archive for one theme of a release.
func TilesURL(base, release, theme string) string {
	if base == "" {
		base = TilesBase
	}
	return strings.TrimRight(base, "/") + "/" + release + "/" + theme + ".pmtiles"
}

// ParquetGlob is the S3 glob of one type's GeoParquet files, for example ("places", "place").
func ParquetGlob(bucket, release, theme, typ string) string {
	if bucket == "" {
		bucket = S3Bucket
	}
	return fmt.Sprintf("s3://%s/release/%s/theme=%s/type=%s/*", bucket, release, theme, typ)
}

func releaseFromHref(href string) string {
	parts := strings.Split(strings.TrimSuffix(href, "/catalog.json"), "/")
	if len(parts) == 0 {
		return ""
	}
	id := parts[len(parts)-1]
	if len(id) < 10 || id[4] != '-' {
		return ""
	}
	return id
}
