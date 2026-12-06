//go:build darwin

package connectivity

import (
	"context"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"golang.org/x/net/route"
)

const rtfIfScope = 0x1000000

// defaultRoutes lists the IPv4 default routes, the primary (unscoped) one first.
func defaultRoutes() ([]defaultRoute, error) {
	b, err := route.FetchRIB(syscall.AF_INET, route.RIBTypeRoute, 0)
	if err != nil {
		return nil, err
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, b)
	if err != nil {
		return nil, err
	}
	var out []defaultRoute
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok || rm.Flags&syscall.RTF_GATEWAY == 0 || rm.Flags&syscall.RTF_UP == 0 || len(rm.Addrs) <= syscall.RTAX_GATEWAY {
			continue
		}
		dst, ok := rm.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		if !ok || dst.IP != [4]byte{} {
			continue
		}
		if len(rm.Addrs) > syscall.RTAX_NETMASK {
			if mask, ok := rm.Addrs[syscall.RTAX_NETMASK].(*route.Inet4Addr); ok && mask.IP != [4]byte{} {
				continue
			}
		}
		gw, ok := rm.Addrs[syscall.RTAX_GATEWAY].(*route.Inet4Addr)
		if !ok {
			continue
		}
		out = append(out, defaultRoute{index: rm.Index, gateway: netip.AddrFrom4(gw.IP), scoped: rm.Flags&rtfIfScope != 0})
	}
	slices.SortStableFunc(out, func(a, b defaultRoute) int {
		switch {
		case a.scoped == b.scoped:
			return 0
		case !a.scoped:
			return -1
		}
		return 1
	})
	return out, nil
}

func hardwarePorts(ctx context.Context) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/networksetup", "-listallhardwareports").Output()
	if err != nil {
		return map[string]string{}
	}
	return parseHardwarePorts(string(out))
}

// routerMAC reads the router's MAC address from the ARP entries in the routing table.
func routerMAC(index int, router netip.Addr) (string, error) {
	b, err := route.FetchRIB(syscall.AF_INET, route.RIBType(syscall.NET_RT_FLAGS), syscall.RTF_LLINFO)
	if err != nil {
		return "", err
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, b)
	if err != nil {
		return "", err
	}
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok || len(rm.Addrs) <= syscall.RTAX_GATEWAY {
			continue
		}
		dst, ok := rm.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		if !ok || netip.AddrFrom4(dst.IP) != router {
			continue
		}
		la, ok := rm.Addrs[syscall.RTAX_GATEWAY].(*route.LinkAddr)
		if !ok || len(la.Addr) != 6 || (la.Index != 0 && la.Index != index) {
			continue
		}
		return net.HardwareAddr(la.Addr).String(), nil
	}
	return "", ErrRouterMACUnknown
}
