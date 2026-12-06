package daemon

import (
	"io"
	"log/slog"
	"os"

	"github.com/atiannicelli/restock/restockd/internal/supervisor"
)

// openLog sends the daemon's log to restockd.log in slog's text form, which the admin API's log readers parse. Dev
// mode also writes to stderr.
func (d *Daemon) openLog() error {
	f := supervisor.NewLogFile(d.cfg.LogFile("restockd"), 10<<20, 5)
	d.logw = f
	var w io.Writer = f
	level := slog.LevelInfo
	if d.cfg.Dev {
		w = io.MultiWriter(f, os.Stderr)
		level = slog.LevelDebug
	}
	d.log = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
	return nil
}
