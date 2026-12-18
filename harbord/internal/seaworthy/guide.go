package seaworthy

import (
	"strings"
)

// The Mac app screens a check can point at (the admin API's fix_screen).
const (
	ScreenServices = "services"
	ScreenStores   = "stores"
	ScreenStorage  = "storage"
	ScreenSharing  = "sharing"
	ScreenMedia    = "media"
	ScreenPhotos   = "photos"
)

// help is what a failing or warning check tells the user beyond its message.
type help struct {
	// impact is what stops working while the check isn't passing.
	impact string
	// steps are the things to do about it, in order.
	steps []string
	// screen is the Mac app screen where the user does them, or "".
	screen string
}

// guide adds the impact, steps and screen to a check that warns or fails. The probes only describe what they found;
// the advice lives here, in one place, so it can be read and reviewed as a whole. A probe that already set a field
// keeps it, and a check with no fix sentence gets the first step as one, so clients that predate steps still show
// something to do.
func guide(c Check) Check {
	if c.Result != Warn && c.Result != Fail {
		return c
	}
	h := helpFor(c)
	if c.Impact == nil && h.impact != "" {
		c.Impact = ptr(h.impact)
	}
	if len(c.Steps) == 0 {
		c.Steps = h.steps
	}
	if c.FixScreen == nil && h.screen != "" {
		c.FixScreen = ptr(h.screen)
	}
	if (c.Fix == nil || *c.Fix == "") && len(c.Steps) > 0 {
		c.Fix = ptr(c.Steps[0])
	}
	return c
}

// Problems are the checks of a run that failed or warned, failures first and each group in the order it ran.
func (r *Run) Problems() []Check {
	var out []Check
	for _, result := range []string{Fail, Warn} {
		for _, c := range r.Checks {
			if c.Result == result {
				out = append(out, c)
			}
		}
	}
	return out
}

func msg(c Check) string {
	if c.Message == nil {
		return ""
	}
	return *c.Message
}

// helpFor returns the guidance for a check. Every check has some: ones this file doesn't know get the generic advice.
func helpFor(c Check) help {
	id := c.ID
	switch {
	case strings.HasPrefix(id, "server."):
		return serverHelp(strings.TrimPrefix(id, "server."), c)
	case strings.HasPrefix(id, "services."):
		return serviceHelp(c)
	case strings.HasPrefix(id, "content."):
		return contentHelp(c)
	case strings.HasPrefix(id, "maps."):
		return help{
			impact: "The map won't draw for anyone, and places won't show on it.",
			steps: []string{
				"Open Stores and check that the map is stowed and its drive is connected.",
				"If it is, choose Resupply now on the map entry to fetch it again.",
				"Run the check again.",
			},
			screen: ScreenStores,
		}
	}
	switch id {
	case "portal.csp":
		return help{
			impact: "Another device's browser could be told to load content from the internet, which breaks the promise that the portal works offline.",
			steps: []string{
				"This is a fault in this build of Snug Harbor, not in your setup.",
				"Update Snug Harbor in Settings › Updates (Check for updates now), then run the check again.",
				"If it still fails, report it at github.com/atiannicelli/snug-harbor/issues and include the message above.",
			},
		}
	case "portal.no_remote":
		return help{
			impact: "Part of the portal would need the internet to load, so it would look broken or blank during an outage.",
			steps: []string{
				"This is a fault in this build of Snug Harbor, not in your setup.",
				"Update Snug Harbor in Settings › Updates (Check for updates now), then run the check again.",
				"If it still fails, report it at github.com/atiannicelli/snug-harbor/issues and include the message above.",
			},
		}
	case "content.stores":
		return help{
			impact: "The check can't tell whether your stowed content is on disk.",
			steps: []string{
				"Quit and reopen Snug Harbor, then run the check again.",
				"If it keeps failing, read the harbord log in /Library/Logs/SnugHarbor for the error.",
			},
			screen: ScreenServices,
		}
	case "media.setup":
		return help{
			impact: "Films, shows and music won't play, and people can't sign in to Jellyfin.",
			steps: []string{
				"Open Settings › Media and read the setup message there.",
				"Snug Harbor retries the setup while Jellyfin runs; if it keeps failing, restart Jellyfin from the Status screen.",
				"Run the check again.",
			},
			screen: ScreenMedia,
		}
	case "media.web":
		return help{
			impact: "Jellyfin isn't reachable from other devices, so nobody can watch or listen.",
			steps: []string{
				"On the Status screen, under Services, choose Restart next to Jellyfin (Start if it's stopped).",
				"If it stops again, its log is in /Library/Logs/SnugHarbor; the last lines usually say why.",
				"Run the check again.",
			},
			screen: ScreenServices,
		}
	case "media.time_machine":
		return help{
			impact: "If the media drive fails, your films and music can't be restored. Snug Harbor doesn't make backups itself.",
			steps: []string{
				"Open System Settings › General › Time Machine and make sure a backup drive is set up.",
				"Remove the media folders from Time Machine's excluded items if they're listed.",
				"Connect the backup drive, or choose Back Up Now.",
			},
			screen: ScreenMedia,
		}
	case "photos.runtime":
		if strings.Contains(msg(c), "isn't installed") {
			return help{
				impact: "Photos can't run, so phones can't back up or show pictures.",
				steps: []string{
					"Open Settings › Photos in the Snug Harbor app.",
					"Choose Install Container Runtime and enter the admin password.",
					"Run the check again.",
				},
				screen: ScreenPhotos,
			}
		}
		return help{
			impact: "After a restart or power cut, Photos stays stopped until someone logs in to the Mac, so phones can't back up in the meantime.",
			steps: []string{
				"Open System Settings › Users & Groups and set Automatically log in as to the admin account.",
				"If you'd rather not use automatic login, log in to the Mac after every restart.",
				"Run the check again.",
			},
			screen: ScreenPhotos,
		}
	case "photos.setup":
		return help{
			impact: "Phones can't connect to Photos until its setup finishes.",
			steps: []string{
				"Open Settings › Photos and read the setup message there.",
				"Snug Harbor retries the setup while Immich runs; if it keeps failing, restart Immich from the Status screen.",
				"Run the check again.",
			},
			screen: ScreenPhotos,
		}
	case "photos.web":
		return help{
			impact: "Phones can't reach Photos, so backups pause and pictures won't load.",
			steps: []string{
				"On the Status screen, under Services, choose Restart next to Immich (Start if it's stopped). It can take a few minutes to come up.",
				"If it stays down, its log is in /Library/Logs/SnugHarbor; the last lines usually say why.",
				"Run the check again.",
			},
			screen: ScreenServices,
		}
	case "photos.time_machine":
		return help{
			impact: "If the drive holding your photos fails, your family's pictures can't be restored. Snug Harbor doesn't make backups itself.",
			steps: []string{
				"Open System Settings › General › Time Machine and make sure a backup drive is set up.",
				"Remove the photo library and Snug Harbor's data folder from Time Machine's excluded items if they're listed.",
				"Connect the backup drive, or choose Back Up Now.",
			},
			screen: ScreenPhotos,
		}
	case "search.places":
		return help{
			impact: "Searching for a place or address returns nothing.",
			steps: []string{
				"Open Stores and check that a map with place search is stowed and its drive is connected.",
				"On the Status screen, under Services, restart Search.",
				"Run the check again.",
			},
			screen: ScreenStores,
		}
	case "ask.round_trip":
		return help{
			impact: "Ask can't answer questions.",
			steps: []string{
				"On the Status screen, under Services, check that Ollama is running; start or restart it if not.",
				"Open Stores and check that an AI model is stowed and its drive is connected.",
				"Run the check again. The first answer after a restart can be slow while the model loads.",
			},
			screen: ScreenServices,
		}
	case "offline.detected":
		return help{
			impact: "The drill can't prove Snug Harbor notices an outage, so sharing might not turn on by itself when the internet drops.",
			steps: []string{
				"Make sure the cable between the router and the modem is unplugged, or the modem is off. Leave the router on.",
				"Wait about a minute, then run the drill again.",
			},
		}
	case "lan.auto_share":
		return help{
			impact: "Other devices can't reach Snug Harbor during an outage unless you turn sharing on by hand.",
			steps: []string{
				"Open Sharing and check that Share on the network is set to Always on home networks or Only during an outage.",
				"Run the drill again.",
			},
			screen: ScreenSharing,
		}
	}
	if strings.HasPrefix(id, "portal.") {
		return help{
			impact: "That part of the portal may not load for other devices on your network.",
			steps: []string{
				"On the Status screen, under Services, check the gateway and the service behind that page; start or restart whichever isn't running.",
				"If everything is running, read the harbord log in /Library/Logs/SnugHarbor; the last lines usually say why.",
				"Run the check again.",
			},
			screen: ScreenServices,
		}
	}
	return help{
		impact: "Part of Snug Harbor may not work until this is fixed.",
		steps: []string{
			"Run the check again, in case it was a one-off.",
			"If it still fails, read the harbord log in /Library/Logs/SnugHarbor for the error.",
		},
		screen: ScreenServices,
	}
}

func serverHelp(id string, c Check) help {
	switch id {
	case "filevault":
		if strings.Contains(msg(c), "being turned off") {
			return help{
				impact: "Until decryption finishes, a restart still stops at the password screen.",
				steps:  []string{"Wait for decryption to finish; you can keep using the Mac.", "Run the check again."},
			}
		}
		if strings.Contains(msg(c), "Couldn't read") {
			return help{
				impact: "Snug Harbor can't tell whether the Mac waits for a password after a restart.",
				steps: []string{
					"Open System Settings › Privacy & Security › FileVault and check that it says FileVault is off.",
					"Run the check again.",
				},
			}
		}
		return help{
			impact: "After a restart or power cut the Mac stops at a password screen, so Snug Harbor and everything stowed stay down until someone types the password.",
			steps: []string{
				"Open System Settings › Privacy & Security › FileVault and choose Turn Off.",
				"Enter the admin password. Decryption runs in the background and can take hours.",
				"Run the check again once it finishes.",
			},
		}
	case "autorestart":
		if strings.Contains(msg(c), "doesn't offer") {
			return help{
				impact: "None on a laptop, which rides through short power cuts on its battery.",
				steps:  []string{"Nothing to do. Plug the Mac into a UPS if you want it to last through longer cuts."},
			}
		}
		if strings.Contains(msg(c), "Couldn't read") {
			return help{
				impact: "Snug Harbor can't tell whether the Mac starts itself after a power cut.",
				steps: []string{
					"Open System Settings › Energy and check Start up automatically after a power failure.",
					"Run the check again.",
				},
			}
		}
		return help{
			impact: "After a power cut the Mac stays off until someone presses its power button, so Snug Harbor is down the whole time.",
			steps: []string{
				"Choose Fix it to let Snug Harbor turn this on, or open System Settings › Energy and turn on Start up automatically after a power failure.",
				"Run the check again.",
			},
		}
	case "sleep":
		if strings.Contains(msg(c), "Couldn't read") {
			return help{
				impact: "Snug Harbor can't tell whether the Mac or its drives go to sleep.",
				steps: []string{
					"Open System Settings › Energy and check that the Mac and its drives never sleep.",
					"Run the check again.",
				},
			}
		}
		return help{
			impact: "A sleeping Mac or drive stops serving, so other devices lose Snug Harbor until it wakes.",
			steps: []string{
				"Choose Fix it to let Snug Harbor turn off sleeping, or open System Settings › Energy and turn on Prevent automatic sleeping when the display is off.",
				"Run the check again.",
			},
		}
	case "automount":
		return help{
			impact: "After a restart your external drives stay unmounted until someone logs in, so everything stowed on them is offline in the meantime.",
			steps: []string{
				"Choose Fix it to let Snug Harbor turn on mounting drives before login. It asks for the admin password.",
				"Run the check again.",
			},
			screen: ScreenStorage,
		}
	case "ups":
		if c.Result == Fail {
			return help{
				impact: "When the UPS battery runs out the Mac loses power suddenly, which can damage drives and the photo database.",
				steps: []string{
					"Choose Fix it to let Snug Harbor set the Mac to shut down at 20% UPS battery or 10 minutes remaining.",
					"Run the check again.",
				},
			}
		}
		return help{
			impact: "A power cut turns the Mac, router and drives off at once, which can damage drives.",
			steps: []string{
				"Connect a UPS to the Mac over USB, with the router and drives plugged into it.",
				"Run the check again. Snug Harbor then offers to set a safe shutdown level.",
				"This stays a warning if you choose not to use a UPS.",
			},
		}
	case "background_item":
		return help{
			impact: "After a restart Snug Harbor doesn't start until someone logs in, so it's down in the meantime.",
			steps: []string{
				"Open System Settings › General › Login Items & Extensions.",
				"Under Allow in the Background, turn on Snug Harbor.",
				"Run the check again.",
			},
		}
	case "firewall":
		if c.Result == Fail {
			return help{
				impact: "Other devices can't open the portal even though sharing is on.",
				steps: []string{
					"Choose Fix it to let Snug Harbor allow harbord through the firewall. It asks for the admin password.",
					"Or open System Settings › Network › Firewall › Options and allow incoming connections for harbord.",
					"Run the check again.",
				},
				screen: ScreenSharing,
			}
		}
		return help{
			impact: "macOS may ask for permission the first time another device connects, and the connection fails until someone clicks Allow on the Mac.",
			steps: []string{
				"Choose Fix it to let Snug Harbor allow harbord through the firewall now.",
				"Run the check again.",
			},
			screen: ScreenSharing,
		}
	case "fixed_address":
		return help{
			impact: "If your router hands this Mac a new address, bookmarks, QR codes and phones pointed at the old address stop working. The harbor.local name still works for most devices.",
			steps: []string{
				"Open your router's settings and add a DHCP reservation for this Mac so it always gets the same address.",
				"Come back to the Sharing screen and choose I've reserved it.",
				"Run the check again.",
			},
			screen: ScreenSharing,
		}
	case "drives":
		if c.Result == Fail {
			return help{
				impact: "Everything stowed on those drives is offline, so it won't open for anyone.",
				steps: []string{
					"Connect the drives, and check the cables and power if they don't appear.",
					"If a drive is gone for good, open Storage and choose another drive for Snug Harbor.",
					"Run the check again.",
				},
				screen: ScreenStorage,
			}
		}
		return help{
			impact: "A drive has a problem that may stop stow from being written or read.",
			steps: []string{
				"Open Storage and read the issue listed under the drive.",
				"Run the check again.",
			},
			screen: ScreenStorage,
		}
	}
	return help{
		impact: "Snug Harbor may not stay up through a restart or power cut.",
		steps: []string{
			"Run the check again, in case it was a one-off.",
			"If it still fails, read the harbord log in /Library/Logs/SnugHarbor for the error.",
		},
		screen: ScreenServices,
	}
}

func serviceHelp(c Check) help {
	name := strings.TrimSuffix(c.Title, " is running")
	if c.Result == Warn {
		return help{
			impact: name + " isn't ready yet, so what depends on it may not load for a minute.",
			steps:  []string{"Wait a minute; large stores take a while to start.", "Run the check again."},
			screen: ScreenServices,
		}
	}
	impact := name + " won't work for anyone until it's running."
	if c.ID == "services.gateway" {
		impact = "Other devices on your network can't reach Snug Harbor at all."
	}
	return help{
		impact: impact,
		steps: []string{
			"On the Status screen, under Services, choose Restart next to " + name + " (Start if it's stopped).",
			"If it stops again, its log is in /Library/Logs/SnugHarbor; the last lines usually say why.",
			"Run the check again.",
		},
		screen: ScreenServices,
	}
}

func contentHelp(c Check) help {
	if strings.Contains(msg(c), "drive isn't mounted") {
		return help{
			impact: "Everything stowed on that drive is offline, so it won't open for anyone.",
			steps: []string{
				"Connect the drive that holds it, and check the cable and power if it doesn't appear.",
				"Open Storage to see whether the drive is listed.",
				"Run the check again.",
			},
			screen: ScreenStorage,
		}
	}
	return help{
		impact: "Part of this item won't open: pages, files or media from it will be missing or fail to load.",
		steps: []string{
			"Open Stores and find the item.",
			"Choose Resupply now. It downloads what's missing again, so the Mac needs the internet for that.",
			"Run the check again once it finishes.",
		},
		screen: ScreenStores,
	}
}
