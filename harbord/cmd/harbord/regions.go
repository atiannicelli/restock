package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/overture"
	"github.com/atiannicelli/snug-harbor/harbord/internal/regions"
)

// regionsCmd implements "harbord catalog regions": build regions.json from Overture divisions.
func regionsCmd(args []string) int {
	fs := flag.NewFlagSet("catalog regions", flag.ContinueOnError)
	out := fs.String("out", "../catalog/regions.json", "file to write")
	release := fs.String("release", "latest", "Overture release id, or latest")
	stacRoot := fs.String("stac-root", "", "Overture STAC catalog URL (default the public one)")
	files := fs.String("files", "", "comma-separated division_area GeoParquet paths or URLs, instead of the release's")
	geometry := fs.Bool("geometry", true, "add simplified polygons; reads every division_area geometry (several GB)")
	tolerance := fs.Float64("tolerance", regions.DefaultTolerance, "polygon simplification tolerance in degrees")
	extDir := fs.String("extension-dir", "", "DuckDB extension directory (default DuckDB's own)")
	offline := fs.Bool("no-install", false, "don't let DuckDB download missing extensions")
	printRelease := fs.Bool("print-release", false, "print the release id --release resolves to and exit")
	if fs.Parse(args) != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *printRelease {
		root := *stacRoot
		if root == "" {
			root = overture.STACRoot
		}
		id, err := overture.Resolve(ctx, http.DefaultClient, root, *release)
		if err != nil {
			fmt.Fprintln(os.Stderr, "regions:", err)
			return 1
		}
		fmt.Println(id)
		return 0
	}
	o := regions.Options{Release: *release, STACRoot: *stacRoot, Geometry: *geometry, Tolerance: *tolerance,
		ExtensionDir: *extDir, Online: !*offline, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	for _, f := range strings.Split(*files, ",") {
		if f = strings.TrimSpace(f); f != "" {
			o.Files = append(o.Files, f)
		}
	}
	f, err := regions.Build(ctx, o)
	if err == nil {
		err = regions.Validate(f)
	}
	if err == nil {
		err = writeAtomic(*out, func(w *os.File) error { return regions.Encode(w, f) })
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "regions:", err)
		return 1
	}
	countries := 0
	for _, r := range f.Regions {
		if r.Subtype == "country" {
			countries++
		}
	}
	fmt.Printf("regions %s (Overture %s): %d countries, %d regions -> %s\n", f.Version, f.Release, countries,
		len(f.Regions)-countries, *out)
	return 0
}

func writeAtomic(path string, write func(*os.File) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
