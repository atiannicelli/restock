// Package daemon wires restockd's components together and runs them.
package daemon

import (
	"context"
	"errors"

	"github.com/atiannicelli/restock/restockd/internal/config"
)

type Daemon struct {
	cfg *config.Config
}

func New(cfg *config.Config) (*Daemon, error) { return &Daemon{cfg: cfg}, nil }

func (d *Daemon) Run(ctx context.Context) error { return errors.New("not wired yet") }
