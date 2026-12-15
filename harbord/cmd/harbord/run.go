package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/daemon"
)

func run(ctx context.Context, cfg *config.Config) error {
	d, err := daemon.New(cfg)
	if err != nil {
		return err
	}
	err = d.Run(ctx)
	if !errors.Is(err, daemon.ErrRestart) {
		return err
	}
	if !cfg.Dev {
		// launchd's KeepAlive starts the daemon again.
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("restart: %w", err)
	}
	return syscall.Exec(exe, append([]string{os.Args[0]}, restartArgs(os.Args[1:], cfg.StateDir)...), os.Environ())
}

// restartArgs keeps the original flags and pins the state directory, so a dev daemon's temporary state survives the
// restart.
func restartArgs(args []string, stateDir string) []string {
	for _, a := range args {
		if a == "--state-dir" || a == "-state-dir" || strings.HasPrefix(a, "--state-dir=") || strings.HasPrefix(a, "-state-dir=") {
			return args
		}
	}
	return append(append([]string{}, args...), "--state-dir="+stateDir)
}
