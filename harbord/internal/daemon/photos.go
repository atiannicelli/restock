package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/immich"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/maps"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// newPhotos builds the Immich service and the launcher of the containers agent that runs it. The agent is a
// LaunchAgent in the Background session of harbord's own user, so it can start before anyone logs in.
func (d *Daemon) newPhotos() *immich.Service {
	exe, err := os.Executable()
	if err != nil {
		exe = "/usr/local/libexec/snug-harbor/harbord"
	}
	label := immich.AgentLabel
	if d.cfg.Dev {
		label += ".dev"
	}
	launcher := &containers.Launcher{
		Label:   label,
		Program: exe,
		Args: []string{"containers", "--run-dir", d.cfg.ContainersRunDir(), "--app-root", d.cfg.ContainerAppRoot(),
			"--container", d.cfg.ContainerPath},
		Plist: filepath.Join(d.cfg.StateDir, label+".plist"),
		Log:   d.cfg.LogFile(immich.ServiceID),
		UID:   os.Getuid(),
	}
	photos := immich.New(immich.Options{
		Config:     d.cfg,
		KV:         d.db,
		VolumeRoot: d.vols.Root,
		Volume:     d.vols.Get,
		Alerts:     d.al,
		Restock: func(ctx context.Context, stockID string) error {
			_, err := d.pipe.Restock(ctx, stockID, false)
			return err
		},
		LanURLs:     d.lanURLs,
		MapStyle:    d.photosMapStyle,
		TimeMachine: d.media.CheckTimeMachine,
		Agent:       containers.NewClient(filepath.Join(d.cfg.ContainersRunDir(), containers.SocketName)),
		Launcher:    launcher,
		Log:         d.log.With("component", "immich"),
	})
	d.media.SetPhotos(photos)
	d.sup.SetBuiltin(supervisor.Builtin{
		Info: supervisor.Info{ID: immich.ServiceID, Title: "Immich", Phase: "3", Port: d.cfg.ImmichPort},
		Kind: "container",
		Status: func(context.Context) (string, string) {
			return photos.SupervisorState()
		},
		Version: photos.Version,
		Serving: func() int {
			if photos.Stocked() {
				return 1
			}
			return 0
		},
		Control: photos.Control,
	})
	return photos
}

func (d *Daemon) lanURLs() []string {
	if d.lan == nil {
		return nil
	}
	return d.lan.State(context.Background()).URLs
}

// photosMapStyle points Immich's map at Snug Harbor's styles, on the gateway's first home-network address (the Bonjour
// name), while a map is stocked. Phones and browsers load the style themselves, so it needs an address they reach.
func (d *Daemon) photosMapStyle() (light, dark string, ok bool) {
	if ok, _ := d.maps.SectionState(context.Background(), nil); !ok {
		return "", "", false
	}
	urls := d.lanURLs()
	if len(urls) == 0 {
		return "", "", false
	}
	base := strings.TrimRight(urls[0], "/") + "/api/v1/maps/styles/"
	if len(maps.StyleIDs) < 2 {
		return "", "", false
	}
	return base + maps.StyleIDs[0] + ".json", base + maps.StyleIDs[1] + ".json", true
}
