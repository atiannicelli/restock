package readiness

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/connectivity"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Server runs the server-readiness checklist from docs/server-setup.md. Every command is read-only.
type Server struct {
	// Exec runs a command and returns its combined output. Defaults to os/exec with a 10 second timeout.
	Exec func(ctx context.Context, name string, args ...string) (string, error)
	// Executable is the daemon binary checked against the firewall. Defaults to os.Executable.
	Executable string
	// LaunchDaemon reports whether harbord runs as a LaunchDaemon. Defaults to "parent is launchd".
	LaunchDaemon func() bool
	// Dev skips the background item check.
	Dev bool
	// ConfirmedAddress returns the IPv4 address the user confirmed as reserved in the router, or "".
	ConfirmedAddress func() string
}

func (s *Server) exec(ctx context.Context, name string, args ...string) (string, error) {
	if s.Exec != nil {
		return s.Exec(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// Checks returns the server group's checks.
func (s *Server) Checks(ctx context.Context, volumes func() []model.Volume) []Check {
	var vols []model.Volume
	if volumes != nil {
		vols = volumes()
	}
	pm, pmErr := s.exec(ctx, "/usr/bin/pmset", "-g")
	settings := pmsetValues(pm)
	return []Check{
		s.fileVault(ctx),
		autorestart(settings, pmErr),
		sleep(settings, pmErr),
		s.automount(ctx, vols),
		s.ups(ctx),
		s.backgroundItem(),
		s.firewall(ctx),
		s.fixedAddress(ctx),
		drives(vols),
	}
}

func check(id, title string) Check {
	return Check{ID: "server." + id, Group: "server", Title: title}
}

func (c Check) with(result, message, fix, action string) Check {
	c.Result = result
	if message != "" {
		c.Message = ptr(message)
	}
	if fix != "" {
		c.Fix = ptr(fix)
	}
	if action != "" {
		c.FixAction = ptr(action)
	}
	return c
}

func (s *Server) fileVault(ctx context.Context) Check {
	c := check("filevault", "FileVault is off")
	out, err := s.exec(ctx, "/usr/bin/fdesetup", "status")
	switch {
	case strings.Contains(out, "FileVault is Off"):
		return c.with(Pass, "", "", "")
	case strings.Contains(out, "FileVault is On"), strings.Contains(out, "Encryption in progress"):
		return c.with(Fail, "With FileVault on, the Mac waits for a password after a restart and Snug Harbor can't start.",
			"Turn FileVault off in System Settings > Privacy & Security > FileVault.", "")
	case strings.Contains(out, "Decryption in progress"):
		return c.with(Warn, "FileVault is being turned off.", "Wait for decryption to finish.", "")
	default:
		return c.with(Warn, "Couldn't read FileVault status: "+brief(out, err), "Run fdesetup status in Terminal.", "")
	}
}

func pmsetValues(out string) map[string]string {
	m := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}

func autorestart(pm map[string]string, err error) Check {
	c := check("autorestart", "Restarts after a power failure")
	v, ok := pm["autorestart"]
	switch {
	case err != nil && len(pm) == 0:
		return c.with(Warn, "Couldn't read power settings: "+err.Error(), "", "")
	case !ok:
		return c.with(Warn, "This Mac doesn't offer restart after a power failure. Laptops ride through power cuts on their battery.", "", "")
	case v == "1":
		return c.with(Pass, "", "", "")
	default:
		return c.with(Fail, "The Mac stays off after a power cut until someone presses the power button.",
			"Turn on Start up automatically after a power failure in System Settings > Energy.", "autorestart")
	}
}

func sleep(pm map[string]string, err error) Check {
	c := check("sleep", "Never sleeps")
	if err != nil && len(pm) == 0 {
		return c.with(Warn, "Couldn't read power settings: "+err.Error(), "", "")
	}
	var bad []string
	if v, ok := pm["sleep"]; ok && v != "0" {
		bad = append(bad, "the Mac sleeps after "+v+" minutes")
	}
	if v, ok := pm["disksleep"]; ok && v != "0" {
		bad = append(bad, "drives sleep after "+v+" minutes")
	}
	if len(bad) == 0 {
		return c.with(Pass, "", "", "")
	}
	return c.with(Fail, upperFirst(strings.Join(bad, " and "))+".",
		"Turn on Prevent automatic sleeping when the display is off in System Settings > Energy.", "no_sleep")
}

func (s *Server) automount(ctx context.Context, vols []model.Volume) Check {
	c := check("automount", "Drives mount before login")
	out, err := s.exec(ctx, "/usr/bin/defaults", "read", "/Library/Preferences/SystemConfiguration/autodiskmount", "AutomountDisksWithoutUserLogin")
	if strings.TrimSpace(out) == "1" && err == nil {
		return c.with(Pass, "", "", "")
	}
	external := false
	for _, v := range vols {
		if v.Adopted && v.Kind == "external" {
			external = true
		}
	}
	if !external {
		return c.with(Pass, "Only the internal disk holds stock.", "", "")
	}
	return c.with(Fail, "External drives mount only after someone logs in, so their stock stays offline after a restart.",
		"Let Snug Harbor turn on mounting drives before login.", "automount")
}

func (s *Server) ups(ctx context.Context) Check {
	c := check("ups", "UPS shuts the Mac down cleanly")
	batt, _ := s.exec(ctx, "/usr/bin/pmset", "-g", "batt")
	var ups, internal bool
	for _, line := range strings.Split(batt, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "-") {
			continue
		}
		if strings.HasPrefix(t, "-InternalBattery") {
			internal = true
		} else {
			ups = true
		}
	}
	if !ups {
		if internal {
			return c.with(Warn, "No UPS is connected. This Mac has a battery, which rides through short power cuts.",
				"Connect a UPS over USB to keep the router and drives powered too.", "")
		}
		return c.with(Warn, "No UPS is connected.", "Connect a UPS over USB so the Mac can shut down cleanly when its battery runs low.", "")
	}
	settings := pmsetValues(must(s.exec(ctx, "/usr/bin/pmset", "-g", "ups")))
	if n, _ := strconv.Atoi(settings["haltlevel"]); n > 0 {
		return c.with(Pass, "", "", "")
	}
	if n, _ := strconv.Atoi(settings["haltremain"]); n > 0 {
		return c.with(Pass, "", "", "")
	}
	return c.with(Fail, "A UPS is connected but the Mac won't shut down before its battery runs out.",
		"Let Snug Harbor set the Mac to shut down at 20% UPS battery or 10 minutes remaining.", "ups_halt")
}

func (s *Server) backgroundItem() Check {
	c := check("background_item", "Snug Harbor starts at boot")
	if s.Dev {
		return c.with(Skipped, "Dev mode runs harbord by hand.", "", "")
	}
	daemon := os.Getppid() == 1
	if s.LaunchDaemon != nil {
		daemon = s.LaunchDaemon()
	}
	if daemon {
		return c.with(Pass, "", "", "")
	}
	return c.with(Warn, "harbord isn't running as a LaunchDaemon, so it won't start before login.",
		"Allow Snug Harbor in System Settings > General > Login Items & Extensions.", "background_item")
}

func (s *Server) firewall(ctx context.Context) Check {
	c := check("firewall", "Firewall lets the gateway through")
	const fw = "/usr/libexec/ApplicationFirewall/socketfilterfw"
	state, err := s.exec(ctx, fw, "--getglobalstate")
	if err != nil && state == "" {
		return c.with(Warn, "Couldn't read the firewall state: "+err.Error(), "", "")
	}
	if strings.Contains(state, "disabled") || strings.Contains(state, "State = 0") {
		return c.with(Pass, "The firewall is off.", "", "")
	}
	exe := s.Executable
	if exe == "" {
		exe, _ = os.Executable()
	}
	out, _ := s.exec(ctx, fw, "--getappblocked", exe)
	switch {
	case strings.Contains(out, "is permitted"):
		return c.with(Pass, "", "", "")
	case strings.Contains(out, "is blocked"):
		return c.with(Fail, "The firewall blocks harbord, so other devices can't reach the portal.",
			"Let Snug Harbor allow harbord through the firewall.", "firewall_allow")
	default:
		return c.with(Warn, "harbord isn't in the firewall's list yet; macOS may ask the first time a device connects.",
			"Let Snug Harbor allow harbord through the firewall.", "firewall_allow")
	}
}

func (s *Server) fixedAddress(ctx context.Context) Check {
	c := check("fixed_address", "Fixed address")
	a, err := connectivity.PrimaryAddress(ctx, s.exec)
	if err != nil {
		return c.with(Skipped, "Couldn't read this Mac's address: "+err.Error()+".", "", "")
	}
	confirmed := ""
	if s.ConfirmedAddress != nil {
		confirmed = s.ConfirmedAddress()
	}
	switch {
	case a.Manual():
		return c.with(Pass, a.IPv4+" is set manually.", "", "")
	case !a.Leased():
		return c.with(Skipped, "Couldn't tell how "+a.Interface+" gets its address ("+a.Method+").", "", "")
	case confirmed == a.IPv4:
		return c.with(Pass, "Your router reserves "+a.IPv4+" for this Mac.", "", "")
	case confirmed != "":
		return c.with(Warn, "This Mac's address changed from "+confirmed+" to "+a.IPv4+" since you confirmed the reservation.",
			"Check the DHCP reservation in your router, then confirm the new address.", "confirm_fixed_address")
	default:
		return c.with(Warn, "Your router assigns "+a.IPv4+" to this Mac and could change it.",
			"Add a DHCP reservation for this Mac in your router, then confirm it.", "confirm_fixed_address")
	}
}

func drives(vols []model.Volume) Check {
	c := check("drives", "Stockpile drives are mounted")
	var missing, issues []string
	for _, v := range vols {
		if !v.Adopted {
			continue
		}
		switch {
		case v.State == "offline":
			missing = append(missing, v.Name)
		case len(v.Issues) > 0:
			issues = append(issues, v.Name+" ("+strings.Join(v.Issues, ", ")+")")
		}
	}
	switch {
	case len(missing) > 0:
		c = c.with(Fail, "Not mounted: "+strings.Join(missing, ", ")+".", "Connect the drives, or release them in Storage.", "")
	case len(issues) > 0:
		c = c.with(Warn, "Needs attention: "+strings.Join(issues, "; ")+".", "Open Storage for details.", "")
	default:
		c = c.with(Pass, "", "", "")
	}
	return c
}

func must(s string, _ error) string { return s }

func brief(out string, err error) string {
	out = strings.TrimSpace(out)
	if out == "" && err != nil {
		return err.Error()
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
