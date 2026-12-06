package connectivity

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Address is the IPv4 configuration of the interface that carries the default route.
type Address struct {
	Interface string
	IPv4      string
	// Method is ipconfig's ConfigMethod: Manual, INFORM, DHCP, BOOTP, ...
	Method string
}

// Manual reports whether the address is set by hand rather than leased from the router.
func (a Address) Manual() bool { return a.Method == "Manual" || a.Method == "INFORM" }

// Leased reports whether the router hands out the address.
func (a Address) Leased() bool { return a.Method == "DHCP" || a.Method == "BOOTP" }

// ErrNoDefaultRoute means the Mac has no IPv4 default route.
var ErrNoDefaultRoute = errors.New("no default route")

// Runner runs a command and returns its combined output.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// PrimaryAddress reads the default-route interface from route and its IPv4 configuration from ipconfig. A nil run
// uses os/exec.
func PrimaryAddress(ctx context.Context, run Runner) (Address, error) {
	if run == nil {
		run = runCommand
	}
	out, err := run(ctx, "/sbin/route", "-n", "get", "default")
	ifc := routeInterface(out)
	if ifc == "" {
		if err != nil {
			return Address{}, fmt.Errorf("%w: %v", ErrNoDefaultRoute, err)
		}
		return Address{}, ErrNoDefaultRoute
	}
	out, err = run(ctx, "/usr/sbin/ipconfig", "getsummary", ifc)
	if err != nil {
		return Address{Interface: ifc}, fmt.Errorf("ipconfig getsummary %s: %w", ifc, err)
	}
	a := parseSummary(out)
	a.Interface = ifc
	if a.IPv4 == "" || a.Method == "" {
		return a, fmt.Errorf("%s has no IPv4 address", ifc)
	}
	return a, nil
}

func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// routeInterface reads the interface from `route -n get default` output.
func routeInterface(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "interface:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// parseSummary reads the first non-link-local IPv4 entry with an address from `ipconfig getsummary` output, a
// nested "key : <dictionary> {" listing whose DHCP packet text never opens or closes a block on its own line.
func parseSummary(out string) Address {
	type entry struct{ method, addr string }
	var (
		path    []string
		entries []entry
	)
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		key, val, _ := strings.Cut(t, " : ")
		key = strings.TrimSpace(key)
		switch {
		case t == "}":
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			continue
		case strings.HasSuffix(t, "{"):
			path = append(path, key)
			if len(path) == 3 && path[1] == "IPv4" {
				entries = append(entries, entry{})
			}
			continue
		}
		if len(path) < 3 || path[1] != "IPv4" || len(entries) == 0 {
			continue
		}
		e := &entries[len(entries)-1]
		switch {
		case len(path) == 3 && key == "ConfigMethod":
			e.method = strings.TrimSpace(val)
		case len(path) == 4 && path[3] == "Addresses" && e.addr == "":
			e.addr = strings.TrimSpace(val)
		}
	}
	for _, e := range entries {
		if e.method != "LinkLocal" && e.addr != "" {
			return Address{IPv4: e.addr, Method: e.method}
		}
	}
	return Address{}
}
