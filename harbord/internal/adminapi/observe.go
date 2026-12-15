package adminapi

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Heartbeat is how often an idle event stream gets a comment line.
var Heartbeat = 15 * time.Second

var eventTypes = map[string]bool{
	events.JobProgress: true, events.JobState: true, events.StoreUpdated: true, events.StoreRemoved: true,
	events.StowPlanUpdated: true, events.StowPlanStale: true, events.QueueState: true, events.ServiceState: true,
	events.LanState: true, events.Connectivity: true, events.AlertRaised: true, events.ManifestUpdated: true,
	events.DockChanged: true, events.SeaworthyUpdated: true, events.Resync: true,
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	var types []string
	for _, raw := range r.URL.Query()["types"] {
		for _, t := range strings.Split(raw, ",") {
			if t = strings.TrimSpace(t); t == "" {
				continue
			}
			if !eventTypes[t] {
				return problem.InvalidParams("Unknown event type " + t + ".")
			}
			types = append(types, t)
		}
	}
	var since uint64
	if h := r.Header.Get("Last-Event-ID"); h != "" {
		since, _ = strconv.ParseUint(h, 10, 64)
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		return problem.Internal("Streaming is not supported.")
	}
	ch, replay, kept, cancel := s.d.Bus.Subscribe(types, since)
	defer cancel()
	if since > s.d.Bus.Seq() {
		kept = false
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(ev events.Event) error {
		b, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b)
		return err
	}
	if !kept {
		if err := write(events.Event{Seq: s.d.Bus.Seq(), Type: events.Resync, At: time.Now().UTC().Truncate(time.Millisecond)}); err != nil {
			return nil
		}
	}
	for _, ev := range replay {
		if write(ev) != nil {
			return nil
		}
	}
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()

	tick := time.NewTicker(Heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case ev := <-ch:
			if write(ev) != nil {
				return nil
			}
			fl.Flush()
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return nil
			}
			fl.Flush()
		}
	}
}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) error {
	state := r.URL.Query().Get("state")
	switch state {
	case "":
		state = "open"
	case "open", "acknowledged", "resolved", "all":
	default:
		return problem.InvalidParams("state must be open, acknowledged, resolved or all.")
	}
	limit, err := api.IntParam(r, "limit", 50, 1, 500)
	if err != nil {
		return err
	}
	list, next, err := s.d.Alerts.List(r.Context(), state, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"alerts": nonNil(list), "next_cursor": next})
	return nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s *Server) ackAlert(w http.ResponseWriter, r *http.Request) error {
	a, err := s.d.Alerts.Acknowledge(r.Context(), r.PathValue("alert_id"))
	if err != nil {
		return err
	}
	api.OK(w, a)
	return nil
}

var logSources = map[string]bool{
	"harbord": true, "gateway": true, "search": true, "kiwix": true, "ollama": true,
	"kolibri": true, "jellyfin": true, "immich": true, "open-webui": true,
}

// builtIn are services that run inside harbord and log to harbord.log with a component attribute.
var builtIn = map[string]bool{"gateway": true, "search": true}

// logFiles returns a source's log files, oldest first.
func (s *Server) logFiles(source string) []string {
	var files []string
	if s.d.LogFiles != nil {
		files = s.d.LogFiles(source)
	} else {
		cur := s.d.Config.LogFile(source)
		files = []string{cur}
		for i := 1; i <= 5; i++ {
			files = append(files, cur+"."+strconv.Itoa(i))
		}
	}
	var out []string
	for i := len(files) - 1; i >= 0; i-- {
		if _, err := os.Stat(files[i]); err == nil {
			out = append(out, files[i])
		}
	}
	return out
}

// lineTime parses the time at the start of a log line: slog's text form (time=...) or a bare RFC 3339 timestamp.
func lineTime(line string) (time.Time, bool) {
	f := strings.TrimPrefix(line, "time=")
	if i := strings.IndexByte(f, ' '); i > 0 {
		f = f[:i]
	}
	t, err := time.Parse(time.RFC3339Nano, strings.Trim(f, `"`))
	return t, err == nil
}

func (s *Server) readLog(source string, tail int, since time.Time) []string {
	files := s.logFiles(source)
	filter := ""
	if len(files) == 0 && builtIn[source] {
		files = s.logFiles("harbord")
		filter = "component=" + source
	}
	ring := make([]string, 0, tail)
	keep := since.IsZero()
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if filter != "" && !strings.Contains(line, filter) {
				continue
			}
			if !since.IsZero() {
				if t, ok := lineTime(line); ok {
					keep = !t.Before(since)
				}
				if !keep {
					continue
				}
			}
			if len(ring) == tail {
				copy(ring, ring[1:])
				ring = ring[:tail-1]
			}
			ring = append(ring, line)
		}
		fh.Close()
	}
	return ring
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) error {
	source := r.URL.Query().Get("source")
	if !logSources[source] {
		return problem.InvalidParams("source must be harbord or a service id.",
			problem.FieldError{Pointer: "/source", Message: "unknown log source"})
	}
	tail, err := api.IntParam(r, "tail", 200, 1, 10000)
	if err != nil {
		return err
	}
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		if since, err = time.Parse(time.RFC3339Nano, v); err != nil {
			return problem.InvalidParams("since must be an RFC 3339 timestamp.")
		}
	}
	lines := s.readLog(source, tail, since)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	for _, l := range lines {
		io.WriteString(w, l)
		io.WriteString(w, "\n")
	}
	return nil
}

func (s *Server) logBundle(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := "harbor-diagnostics-" + time.Now().UTC().Format("20060102T150405Z")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.zip"`)
	w.WriteHeader(http.StatusOK)
	zw := zip.NewWriter(w)
	defer zw.Close()

	addJSON := func(file string, v any) {
		f, err := zw.Create(name + "/" + file)
		if err != nil {
			return
		}
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
	}
	addJSON("host.json", sysinfo.Get())
	addJSON("settings.json", s.d.Settings.Get())
	addJSON("docks.json", s.d.Docks.List())
	addJSON("catalog.json", s.d.Manifest.Info())
	if list, _, err := s.d.Alerts.List(ctx, "all", 500, ""); err == nil {
		addJSON("alerts.json", list)
	}
	if s.d.Bundle != nil {
		for k, v := range s.d.Bundle(ctx) {
			addJSON(k+".json", v)
		}
	}
	for src := range logSources {
		for _, f := range s.logFiles(src) {
			fh, err := os.Open(f)
			if err != nil {
				continue
			}
			if zf, err := zw.Create(name + "/logs/" + filepath.Base(f)); err == nil {
				// The newest 20 MB of each file is plenty for diagnosis.
				if st, err := fh.Stat(); err == nil && st.Size() > 20<<20 {
					_, _ = fh.Seek(st.Size()-20<<20, io.SeekStart)
				}
				_, _ = io.Copy(zf, fh)
			}
			fh.Close()
		}
	}
	return nil
}
