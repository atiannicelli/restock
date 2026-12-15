package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/atiannicelli/snug-harbor/harbord/internal/migrate"
)

func migrateCmd(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "report what would change without changing it")
	skipLaunchd := fs.Bool("skip-launchd", false, "skip launchctl/dscl service and identity operations")
	compat := fs.Bool("compat-symlink", true, "leave a symlink at the old state path, for runtime metadata that remembers it")
	skipChown := fs.Bool("skip-chown", false, "skip ownership changes")
	adoptVolumes := fs.Bool("adopt-volumes", true, "rename <mount>/Restock -> <mount>/SnugHarbor when found")
	oldState := fs.String("old-state-dir", migrate.OldStateDir, "old Restock state dir")
	newState := fs.String("new-state-dir", migrate.NewStateDir, "new Snug Harbor state dir")
	oldLog := fs.String("old-log-dir", migrate.OldLogDir, "old Restock log dir")
	newLog := fs.String("new-log-dir", migrate.NewLogDir, "new Snug Harbor log dir")
	var roots stringListFlag
	fs.Var(&roots, "volume-root", "mount point to scan for Restock/ (repeatable; / and internal root always checked)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	report, err := migrate.Run(context.Background(), migrate.Options{
		OldStateDir:     *oldState,
		NewStateDir:     *newState,
		OldLogDir:       *oldLog,
		NewLogDir:       *newLog,
		AdoptOldVolumes: *adoptVolumes,
		VolumeRoots:     roots,
		DryRun:          *dry,
		SkipLaunchd:     *skipLaunchd,
		SkipChown:       *skipChown,
		CompatSymlink:   *compat,
	})
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(report)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		return 1
	}
	return 0
}

type stringListFlag []string

func (s *stringListFlag) String() string { return fmt.Sprint(*s) }
func (s *stringListFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}
