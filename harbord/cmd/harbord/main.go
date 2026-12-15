// Command harbord is the Snug Harbor daemon.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "version", "--version", "-version":
			if len(args) > 1 && args[1] == "--manifest-key" {
				// What the build trusts to sign the catalog; empty when no key was baked in.
				fmt.Println(config.ManifestPublicKey)
				return
			}
			fmt.Println(config.Version)
			return
		case "catalog":
			os.Exit(catalogCmd(args[1:]))
		case "containers":
			os.Exit(containersCmd(args[1:]))
		case "migrate":
			os.Exit(migrateCmd(args[1:]))
		}
	}
	cfg, err := config.Parse(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "harbord:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "harbord:", err)
		os.Exit(1)
	}
}
