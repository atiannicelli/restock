package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/seaworthy"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/immich"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
)

// seaworthyEndpoints are the portal pages and API endpoints a full run requests through the gateway: the pages
// every portal has, plus the main page of every stowed book and the endpoints of the stowed sections.
func (d *Daemon) seaworthyEndpoints(ctx context.Context) []seaworthy.Endpoint {
	eps := []seaworthy.Endpoint{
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
		eps = append(eps, seaworthy.Endpoint{ID: "portal.library", Group: "portal",
			Title: "The library API answers", Path: "/api/v1/library/books"})
		books, _, err := d.kiwix.Books(ctx, "", "", "")
		if err == nil {
			for _, b := range books {
				if b.URL == "" || b.State == model.StoreOffline {
					continue
				}
				eps = append(eps, seaworthy.Endpoint{
					ID:      "content." + b.StoreID + ".main_page",
					Group:   "content",
					Title:   b.Title + " opens its main page",
					Path:    b.URL,
					Subject: &model.Subject{StoreID: b.StoreID, SupplyID: b.SupplyID},
				})
			}
		}
	}
	if d.mapsAvailable(ctx) {
		eps = append(eps, seaworthy.Endpoint{ID: "portal.maps", Group: "maps", Title: "The maps API answers",
			Path: "/api/v1/maps"})
	}
	if d.index.Available() {
		eps = append(eps, seaworthy.Endpoint{ID: "portal.places", Group: "search",
			Title: "Place categories answer", Path: "/api/v1/places/categories"})
	}
	if d.media.Running() {
		eps = append(eps,
			seaworthy.Endpoint{ID: "portal.media", Group: "media", Title: "The media API answers", Path: "/api/v1/media"},
			seaworthy.Endpoint{ID: "media.web", Group: "media", Title: "Jellyfin answers through the gateway",
				Path: "/media/health"})
	}
	if d.photos.Running() {
		eps = append(eps, seaworthy.Endpoint{ID: "portal.photos", Group: "photos", Title: "The photos API answers",
			Path: "/api/v1/photos"})
	}
	return eps
}

func (d *Daemon) seaworthyProbes() []seaworthy.Probe {
	return []seaworthy.Probe{
		{Level: seaworthy.Full, Run: d.probeMaps},
		{Level: seaworthy.Full, Run: d.probePlaces},
		{Level: seaworthy.Full, Run: d.probeAsk},
		{Level: seaworthy.Quick, Run: d.probeMedia},
		{Level: seaworthy.Quick, Run: d.probePhotos},
	}
}

// probeMedia checks Jellyfin's setup and that Time Machine backs up the media. Time Machine is only ever a warning:
// Snug Harbor doesn't make backups.
func (d *Daemon) probeMedia(ctx context.Context) []seaworthy.Check {
	if !d.media.Stowed() {
		return nil
	}
	st := d.media.Status(ctx)
	setup := check("media.setup", "media", "Jellyfin is set up", nil, false)
	switch {
	case st.Setup.Error != nil:
		setup.Result = seaworthy.Fail
		setup.Message = st.Setup.Error
		setup.Fix = model.Ptr("Open Settings › Media. Snug Harbor tries the setup again while Jellyfin runs.")
	case !st.Setup.Done:
		setup.Result = seaworthy.Warn
		msg := "Snug Harbor sets Jellyfin up once it runs."
		if st.StateReason != nil {
			msg = *st.StateReason
		}
		setup.Message = &msg
	}
	tm := check("media.time_machine", "media", "Time Machine backs up the media", nil, false)
	if t := st.TimeMachine; t != nil && t.State != jellyfin.TMOK {
		tm.Result = seaworthy.Warn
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
	return []seaworthy.Check{setup, tm}
}

// probePhotos checks that Immich can start, that it is set up and answers on its own gateway port, and that Time
// Machine backs up the photos. When macOS won't start the container runtime before a login, it suggests automatic
// login rather than failing: Photos then starts when the admin logs in.
func (d *Daemon) probePhotos(ctx context.Context) []seaworthy.Check {
	if !d.photos.Stowed() {
		return nil
	}
	st := d.photos.Status(ctx)
	rt := check("photos.runtime", "photos", "Photos can start without anyone logged in", nil, false)
	switch st.Runtime {
	case "not_installed":
		rt.Result = seaworthy.Fail
		rt.Message = model.Ptr("Apple's container runtime, which runs Immich, isn't installed.")
		rt.Fix = model.Ptr("Open Settings › Photos in the Snug Harbor app and install it.")
	case containers.StateWaitingForLogin:
		rt.Result = seaworthy.Warn
		rt.Message = model.Ptr("macOS won't start the container runtime until someone logs in, so " +
			strings.ToLower(immich.ReasonWaitingForLogin[:1]) + immich.ReasonWaitingForLogin[1:] + ".")
		rt.Fix = model.Ptr("Turn on automatic login for the admin in System Settings › Users & Groups, so Photos " +
			"starts after a power cut.")
	case containers.StateFailed:
		rt.Result = seaworthy.Fail
		rt.Message = st.StateReason
	}
	setup := check("photos.setup", "photos", "Immich is set up", nil, false)
	switch {
	case st.Setup.Error != nil:
		setup.Result = seaworthy.Fail
		setup.Message = st.Setup.Error
		setup.Fix = model.Ptr("Open Settings › Photos. Snug Harbor tries the setup again while Immich runs.")
	case !st.Setup.Done:
		setup.Result = seaworthy.Warn
		msg := "Snug Harbor sets Immich up once it runs."
		if st.StateReason != nil {
			msg = *st.StateReason
		}
		setup.Message = &msg
	}
	out := []seaworthy.Check{rt, setup}
	if d.photos.Running() {
		out = append(out, d.probePhotosPort(ctx))
	}
	tm := check("photos.time_machine", "photos", "Time Machine backs up the photos", nil, false)
	if t := st.TimeMachine; t != nil && t.State != jellyfin.TMOK {
		tm.Result = seaworthy.Warn
		tm.Message = &t.Message
		switch t.State {
		case jellyfin.TMNoDestination:
			tm.Fix = model.Ptr("Set up Time Machine in System Settings › General › Time Machine. Snug Harbor holds the " +
				"only copy of photos people delete from their phones.")
		case jellyfin.TMExcluded:
			tm.Fix = model.Ptr("Remove the photo library and Snug Harbor's data folder from Time Machine's excluded items.")
		case jellyfin.TMStale:
			tm.Fix = model.Ptr("Connect the Time Machine drive, or choose Back Up Now.")
		}
	}
	return append(out, tm)
}

// probePhotosPort pings Immich through the gateway's Photos port, the address the phone apps use.
func (d *Daemon) probePhotosPort(ctx context.Context) seaworthy.Check {
	u := "http://127.0.0.1:" + strconv.Itoa(d.cfg.PhotosPort) + "/api/server/ping"
	err := func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered %s", u, resp.Status)
		}
		return nil
	}()
	return check("photos.web", "photos", "Immich answers on the Photos port", err, false)
}

func check(id, group, title string, err error, skip bool) seaworthy.Check {
	c := seaworthy.Check{ID: id, Group: group, Title: title, Result: seaworthy.Pass}
	switch {
	case skip:
		c.Result = seaworthy.Skipped
	case err != nil:
		c.Result = seaworthy.Fail
		msg := err.Error()
		c.Message = &msg
	}
	return c
}

// probePlaces runs a place search through the index, near the middle of its coverage.
func (d *Daemon) probePlaces(ctx context.Context) []seaworthy.Check {
	if !d.index.Available() {
		return []seaworthy.Check{check("search.places", "search", "A place search answers", nil, true)}
	}
	_, err := d.index.SearchPlaces(ctx, search.PlaceQuery{Group: "hospital", Limit: 1})
	return []seaworthy.Check{check("search.places", "search", "A place search answers", err, false)}
}

// probeAsk sends one short prompt to the chat model Ask uses.
func (d *Daemon) probeAsk(ctx context.Context) []seaworthy.Check {
	m := d.ask.ChatModel(ctx)
	if m == nil {
		return []seaworthy.Check{check("ask.round_trip", "ask", "The AI model answers", nil, true)}
	}
	out, err := d.ollama.Generate(ctx, m.Name, "Reply with the single word OK.")
	if err == nil && strings.TrimSpace(out) == "" {
		err = fmt.Errorf("%s returned an empty answer", m.Name)
	}
	c := check("ask.round_trip", "ask", m.Title+" answers", err, false)
	c.Subject = &model.Subject{StoreID: m.StoreID}
	return []seaworthy.Check{c}
}

// probeMaps loads the tile at each archive's centre at three zooms from every stowed map, through the gateway. A
// missing tile is only a warning: sparse themes have no data at some points.
func (d *Daemon) probeMaps(ctx context.Context) []seaworthy.Check {
	var out []seaworthy.Check
	client := loopbackClient()
	for _, t := range d.mapArchives(ctx) {
		u := d.gw.LoopbackURL() + "/maps/data/" + url.PathEscape(t.storeID) + "/" + t.theme + ".pmtiles"
		missing, err := probeTiles(ctx, client, u)
		c := check("maps."+t.storeID+"."+t.theme, "maps", t.title+" loads tiles", err, false)
		if err == nil && len(missing) > 0 {
			c.Result = seaworthy.Warn
			msg := fmt.Sprintf("No tile at the map's centre at zoom %v.", missing)
			c.Message = &msg
		}
		c.Subject = &model.Subject{StoreID: t.storeID, SupplyID: t.supplyID}
		out = append(out, c)
	}
	return out
}
