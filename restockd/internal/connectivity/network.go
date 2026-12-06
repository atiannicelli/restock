package connectivity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strings"
)

// Network identifies the LAN the Mac is on by its default router's MAC address and the subnet, which needs no
// Location permission (unlike the Wi-Fi network name) and also works on Ethernet.
type Network struct {
	ID         string `json:"id"`
	Interface  string `json:"interface"`
	Subnet     string `json:"subnet"`
	RouterIPv4 string `json:"router_ipv4"`
	RouterMAC  string `json:"router_mac"`
}

var (
	// ErrNoRouter means the Mac has no IPv4 default router, so the network can't be identified.
	ErrNoRouter = errors.New("no default router")
	// ErrRouterMACUnknown means the router's MAC address isn't in the ARP table. The returned Network has
	// everything but RouterMAC and ID.
	ErrRouterMACUnknown = errors.New("the router's MAC address is unknown")
)

// NetworkID is the stable identifier of a router MAC and subnet pair.
func NetworkID(routerMAC, subnet string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(routerMAC) + " " + subnet))
	return hex.EncodeToString(sum[:8])
}

// CurrentNetwork identifies the network of the primary default route.
func CurrentNetwork(context.Context) (Network, error) {
	routes, err := defaultRoutes()
	if err != nil {
		return Network{}, err
	}
	if len(routes) == 0 {
		return Network{}, ErrNoRouter
	}
	r := routes[0]
	ifc, err := net.InterfaceByIndex(r.index)
	if err != nil {
		return Network{}, err
	}
	n := Network{Interface: ifc.Name, RouterIPv4: r.gateway.String()}
	p, ok := subnetOf(ifc, r.gateway)
	if !ok {
		return n, ErrNoRouter
	}
	n.Subnet = p.String()
	mac, err := routerMAC(r.index, r.gateway)
	if err != nil {
		return n, err
	}
	n.RouterMAC = mac
	n.ID = NetworkID(mac, n.Subnet)
	return n, nil
}

// subnetOf returns the interface's IPv4 prefix that contains the router.
func subnetOf(ifc *net.Interface, router netip.Addr) (netip.Prefix, bool) {
	addrs, err := ifc.Addrs()
	if err != nil {
		return netip.Prefix{}, false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok || !ip.Unmap().Is4() {
			continue
		}
		ones, _ := ipn.Mask.Size()
		p := netip.PrefixFrom(ip.Unmap(), ones).Masked()
		if p.Contains(router) {
			return p, true
		}
	}
	return netip.Prefix{}, false
}
