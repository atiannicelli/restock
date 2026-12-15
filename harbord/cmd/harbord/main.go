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
