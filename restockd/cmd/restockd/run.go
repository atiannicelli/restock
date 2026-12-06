package main

import (
	"context"

	"github.com/atiannicelli/restock/restockd/internal/config"
	"github.com/atiannicelli/restock/restockd/internal/daemon"
)

func run(ctx context.Context, cfg *config.Config) error {
	d, err := daemon.New(cfg)
	if err != nil {
		return err
	}
	return d.Run(ctx)
}
