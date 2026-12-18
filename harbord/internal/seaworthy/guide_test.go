package seaworthy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
)

// knownChecks is every check id the probes produce, with the messages that pick between their variants.
var knownChecks = []struct{ id, title, message string }{
	{"server.filevault", "FileVault is off", "With FileVault on, the Mac waits for a password"},
	{"server.filevault", "FileVault is off", "FileVault is being turned off."},
	{"server.filevault", "FileVault is off", "Couldn't read FileVault status: x"},
	{"server.autorestart", "Restarts after a power failure", "The Mac stays off after a power cut"},
	{"server.autorestart", "Restarts after a power failure", "This Mac doesn't offer restart after a power failure."},
	{"server.autorestart", "Restarts after a power failure", "Couldn't read power settings: x"},
	{"server.sleep", "Never sleeps", "The Mac sleeps after 1 minutes."},
	{"server.sleep", "Never sleeps", "Couldn't read power settings: x"},
	{"server.automount", "Drives mount before login", "External drives mount only after someone logs in"},
	{"server.ups", "UPS shuts the Mac down cleanly", "No UPS is connected."},
	{"server.ups", "UPS shuts the Mac down cleanly", "A UPS is connected but the Mac won't shut down"},
	{"server.background_item", "Snug Harbor starts at boot", "harbord isn't running as a LaunchDaemon"},
	{"server.firewall", "Firewall lets the gateway through", "The firewall blocks harbord"},
	{"server.firewall", "Firewall lets the gateway through", "harbord isn't in the firewall's list yet"},
	{"server.fixed_address", "Fixed address", "Your router assigns 192.168.1.20 to this Mac"},
	{"server.drives", "Stores drives are mounted", "Not mounted: A."},
	{"server.drives", "Stores drives are mounted", "Needs attention: A (x)."},
	{"services.kiwix", "Kiwix is running", "It is stopped."},
	{"services.gateway", "Gateway is running", "It is failed."},
	{"content.stores", "Store list", "boom"},
	{"content.stk_1.files", "Wikipedia is on disk", "Its drive isn't mounted."},
	{"content.stk_1.files", "Wikipedia is on disk", "2 of 9 files are missing, for example a.zim."},
	{"portal.csp", "The portal blocks remote content", "x"},
	{"portal.no_remote", "The portal loads nothing from the internet", "x"},
	{"portal.status", "The status API answers", "x"},
	{"maps.stk_1.light", "Map loads tiles", "x"},
	{"search.places", "A place search answers", "x"},
	{"ask.round_trip", "The AI model answers", "x"},
	{"media.setup", "Jellyfin is set up", "x"},
	{"media.web", "Jellyfin answers through the gateway", "x"},
	{"media.time_machine", "Time Machine backs up the media", "x"},
	{"photos.runtime", "Photos can start without anyone logged in", "Apple's container runtime, which runs Immich, isn't installed."},
	{"photos.runtime", "Photos can start without anyone logged in", "macOS won't start the container runtime until someone logs in"},
	{"photos.setup", "Immich is set up", "x"},
	{"photos.web", "Immich answers on the Photos port", "x"},
	{"photos.time_machine", "Time Machine backs up the photos", "x"},
	{"offline.detected", "Snug Harbor noticed the internet is down", "x"},
	{"lan.auto_share", "Sharing turned on by itself", "x"},
	{"something.new", "A check this file hasn't heard of", "x"},
}

func TestEveryProblemGetsGuidance(t *testing.T) {
	for _, k := range knownChecks {
		for _, result := range []string{Warn, Fail} {
			t.Run(k.id+"/"+result+"/"+k.message, func(t *testing.T) {
				got := guide(Check{ID: k.id, Group: "server", Title: k.title, Result: result, Message: ptr(k.message)})
				if got.Impact == nil || *got.Impact == "" {
					t.Error("no impact")
				}
				if len(got.Steps) == 0 {
					t.Fatal("no steps")
				}
				if got.Fix == nil || *got.Fix != got.Steps[0] {
					t.Errorf("fix = %q, want the first step %q", deref(got.Fix), got.Steps[0])
				}
				if got.FixScreen == nil {
					// The Mac's own settings, build faults and the drill happen outside the app's screens, so their
					// steps say where to go instead.
					switch {
					case strings.HasPrefix(k.id, "server."), k.id == "portal.csp", k.id == "portal.no_remote",
						k.id == "offline.detected":
					default:
						t.Errorf("no fix_screen for %s", k.id)
					}
				}
				for _, s := range got.Steps {
					if s == "" || strings.Contains(s, "  ") || strings.HasPrefix(s, " ") {
						t.Errorf("step %q is empty or badly spaced", s)
					}
				}
				if err := apitest.Admin(t).ValidateValue("SeaworthyCheck", got); err != nil {
					t.Errorf("check doesn't match the contract: %v", err)
				}
			})
		}
	}
}

func TestPassingChecksGetNoGuidance(t *testing.T) {
	for _, result := range []string{Pass, Skipped} {
		got := guide(Check{ID: "server.sleep", Result: result})
		if got.Impact != nil || got.Steps != nil || got.FixScreen != nil || got.Fix != nil {
			t.Errorf("%s check got guidance: %+v", result, got)
		}
	}
}

func TestGuidanceKeepsWhatTheProbeSet(t *testing.T) {
	got := guide(Check{ID: "server.sleep", Result: Fail, Fix: ptr("Do this."), Impact: ptr("It breaks."),
		Steps: []string{"One."}, FixScreen: ptr(ScreenMedia)})
	if deref(got.Fix) != "Do this." || deref(got.Impact) != "It breaks." || len(got.Steps) != 1 || deref(got.FixScreen) != ScreenMedia {
		t.Errorf("guide overwrote the probe's own fields: %+v", got)
	}
}

func TestServiceGuidanceNamesTheService(t *testing.T) {
	got := guide(Check{ID: "services.kiwix", Title: "Kiwix is running", Result: Fail})
	if !strings.Contains(*got.Impact, "Kiwix") || !strings.Contains(got.Steps[0], "Restart next to Kiwix") {
		t.Errorf("service guidance doesn't name the service: %+v", got)
	}
	if *got.FixScreen != ScreenServices {
		t.Errorf("fix_screen = %q", *got.FixScreen)
	}
}

func TestRunsCarryGuidance(t *testing.T) {
	f := newFixture(t, nil)
	os.Truncate(filepath.Join(f.root, f.entry.Internal.Path, "appropedia.zim"), 5)
	run, err := f.r.Start(Full)
	if err != nil {
		t.Fatal(err)
	}
	run = f.waitState(t, run.ID, Passed, Warned, Failed)
	problems := 0
	for _, c := range run.Checks {
		switch c.Result {
		case Fail, Warn:
			problems++
			if c.Impact == nil || len(c.Steps) == 0 || c.Fix == nil {
				t.Errorf("%s has no guidance: %+v", c.ID, c)
			}
		default:
			if c.Impact != nil || c.Steps != nil {
				t.Errorf("%s (%s) has guidance it doesn't need", c.ID, c.Result)
			}
		}
		if err := apitest.Admin(t).ValidateValue("SeaworthyCheck", c); err != nil {
			t.Errorf("%s doesn't match the contract: %v", c.ID, err)
		}
	}
	if problems == 0 {
		t.Fatal("the run found no problems, so it proved nothing")
	}
	files := results(run.Checks)["content."+f.entry.ID+".files"]
	if deref(files.FixScreen) != ScreenStores || !strings.Contains(files.Steps[0], "Open Stores") {
		t.Errorf("a store's missing files should point at Stores: %+v", files)
	}
}
