package daemon

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/atiannicelli/restock/restockd/internal/model"
	"github.com/atiannicelli/restock/restockd/internal/readiness"
	"github.com/atiannicelli/restock/restockd/internal/search"
	"github.com/atiannicelli/restock/restockd/internal/services/jellyfin"
)

// readinessEndpoints are the portal pages and API endpoints a full run requests through the gateway: the pages
// every portal has, plus the main page of every stocked book and the endpoints of the stocked sections.
func (d *Daemon) readinessEndpoints(ctx context.Context) []readiness.Endpoint {
	eps := []readiness.Endpoint{
		{ID: "portal.home", Group: "portal", Title: "The portal home page loads", Path: "/"},
		{ID: "portal.status", Group: "portal", Title: "The status API answers", Path: "/api/v1/status"},
		{ID: "portal.sections", Group: "portal", Title: "The sections API answers", Path: "/api/v1/sections"},
		{ID: "portal.search", Group: "portal", Title: "Unified search answers", Path: "/api/v1/search?q=water"},
		{ID: "portal.files", Group: "portal", Title: "The files API answers", Path: "/api/v1/files"},
		{ID: "portal.sources", Group: "portal", Title: "The sources API answers", Path: "/api/v1/sources"},
		{ID: "portal.ask", Group: "portal", Title: "The Ask API answers", Path: "/api/v1/ask"},
		{ID: "portal.documents", Group: "portal", Title: "The documents API answers", Path: "/api/v1/documents"},
	}
	if ok, _ := d.kiwix.SectionState(ctx, nil); ok {
		eps = append(eps, readiness.Endpoint{ID: "portal.library", Group: "portal",
			Title: "The library API answers", Path: "/api/v1/library/books"})
		books, _, err := d.kiwix.Books(ctx, "", "", "")
		if err == nil {
			for _, b := range books {
				if b.URL == "" || b.State == model.StockOffline {
					continue
				}
				eps = append(eps, readiness.Endpoint{
					ID:      "content." + b.StockID + ".main_page",
					Group:   "content",
					Title:   b.Title + " opens its main page",
					Path:    b.URL,
					Subject: &model.Subject{StockID: b.StockID, ItemID: b.ItemID},
				})
			}
		}
	}
	if d.mapsAvailable(ctx) {
		eps = append(eps, readiness.Endpoint{ID: "portal.maps", Group: "maps", Title: "The maps API answers",
			Path: "/api/v1/maps"})
	}
	if d.index.Available() {
		eps = append(eps, readiness.Endpoint{ID: "portal.places", Group: "search",
			Title: "Place categories answer", Path: "/api/v1/places/categories"})
	}
	if d.media.Running() {
		eps = append(eps,
			readiness.Endpoint{ID: "portal.media", Group: "media", Title: "The media API answers", Path: "/api/v1/media"},
			readiness.Endpoint{ID: "media.web", Group: "media", Title: "Jellyfin answers through the gateway",
				Path: "/media/health"})
	}
	return eps
}

func (d *Daemon) readinessProbes() []readiness.Probe {
	return []readiness.Probe{
		{Level: readiness.Full, Run: d.probeMaps},
		{Level: readiness.Full, Run: d.probePlaces},
		{Level: readiness.Full, Run: d.probeAsk},
		{Level: readiness.Quick, Run: d.probeMedia},
	}
}

// probeMedia checks Jellyfin's setup and that Time Machine backs up the media. Time Machine is only ever a warning:
// Restock doesn't make backups.
func (d *Daemon) probeMedia(ctx context.Context) []readiness.Check {
	if !d.media.Stocked() {
		return nil
	}
	st := d.media.Status(ctx)
	setup := check("media.setup", "media", "Jellyfin is set up", nil, false)
	switch {
	case st.Setup.Error != nil:
		setup.Result = readiness.Fail
		setup.Message = st.Setup.Error
		setup.Fix = model.Ptr("Open Settings › Media. Restock tries the setup again while Jellyfin runs.")
	case !st.Setup.Done:
		setup.Result = readiness.Warn
		msg := "Restock sets Jellyfin up once it runs."
		if st.StateReason != nil {
			msg = *st.StateReason
		}
		setup.Message = &msg
	}
	tm := check("media.time_machine", "media", "Time Machine backs up the media", nil, false)
	if t := st.TimeMachine; t != nil && t.State != jellyfin.TMOK {
		tm.Result = readiness.Warn
		tm.Message = &t.Message
		switch t.State {
		case jellyfin.TMNoDestination:
			tm.Fix = model.Ptr("Set up Time Machine in System Settings › General › Time Machine, with a backup drive " +
				"at least as big as the media drive.")
		case jellyfin.TMExcluded:
			tm.Fix = model.Ptr("Remove the media folders from Time Machine's excluded items.")
		case jellyfin.TMStale:
			tm.Fix = model.Ptr("Connect the Time Machine drive, or choose Back Up Now.")
		}
	}
	return []readiness.Check{setup, tm}
}

func check(id, group, title string, err error, skip bool) readiness.Check {
	c := readiness.Check{ID: id, Group: group, Title: title, Result: readiness.Pass}
	switch {
	case skip:
		c.Result = readiness.Skipped
	case err != nil:
		c.Result = readiness.Fail
		msg := err.Error()
		c.Message = &msg
	}
	return c
}

// probePlaces runs a place search through the index, near the middle of its coverage.
func (d *Daemon) probePlaces(ctx context.Context) []readiness.Check {
	if !d.index.Available() {
		return []readiness.Check{check("search.places", "search", "A place search answers", nil, true)}
	}
	_, err := d.index.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital", Limit: 1})
	return []readiness.Check{check("search.places", "search", "A place search answers", err, false)}
}

// probeAsk sends one short prompt to the chat model Ask uses.
func (d *Daemon) probeAsk(ctx context.Context) []readiness.Check {
	m := d.ask.ChatModel(ctx)
	if m == nil {
		return []readiness.Check{check("ask.round_trip", "ask", "The AI model answers", nil, true)}
	}
	out, err := d.ollama.Generate(ctx, m.Name, "Reply with the single word OK.")
	if err == nil && strings.TrimSpace(out) == "" {
		err = fmt.Errorf("%s returned an empty answer", m.Name)
	}
	c := check("ask.round_trip", "ask", m.Title+" answers", err, false)
	c.Subject = &model.Subject{StockID: m.StockID}
	return []readiness.Check{c}
}

// probeMaps loads the tile at each archive's centre at three zooms from every stocked map, through the gateway. A
// missing tile is only a warning: sparse themes have no data at some points.
func (d *Daemon) probeMaps(ctx context.Context) []readiness.Check {
	var out []readiness.Check
	client := loopbackClient()
	for _, t := range d.mapArchives(ctx) {
		u := d.gw.LoopbackURL() + "/maps/data/" + url.PathEscape(t.stockID) + "/" + t.theme + ".pmtiles"
		missing, err := probeTiles(ctx, client, u)
		c := check("maps."+t.stockID+"."+t.theme, "maps", t.title+" loads tiles", err, false)
		if err == nil && len(missing) > 0 {
			c.Result = readiness.Warn
			msg := fmt.Sprintf("No tile at the map's centre at zoom %v.", missing)
			c.Message = &msg
		}
		c.Subject = &model.Subject{StockID: t.stockID, ItemID: t.itemID}
		out = append(out, c)
	}
	return out
}
