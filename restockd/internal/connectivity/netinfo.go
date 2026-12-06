package connectivity

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// Interface kinds (admin LanState.interfaces[].kind).
const (
	KindEthernet = "ethernet"
	KindWiFi     = "wifi"
	KindOther    = "other"
)

// Interface is a LAN interface with an address, as listed in the admin LanState.
type Interface struct {
	Name   string   `json:"name"`
	Kind   string   `json:"kind"`
	IPv4   *string  `json:"ipv4"`
	IPv6   []string `json:"ipv6,omitempty"`
	MAC    string   `json:"mac,omitempty"`
	Router *string  `json:"router"`
	// Index is the interface index, used to register Bonjour records per interface.
	Index int `json:"-"`
}

// Addrs returns the interface's addresses, IPv4 first.
func (i Interface) Addrs() []netip.Addr {
	var out []netip.Addr
	if i.IPv4 != nil {
		if a, err := netip.ParseAddr(*i.IPv4); err == nil {
			out = append(out, a)
		}
	}
	for _, s := range i.IPv6 {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// NetInfo reports the Mac's LAN interfaces and its router.
type NetInfo interface {
	// Interfaces lists the up, non-loopback interfaces that have an address.
	Interfaces(ctx context.Context) ([]Interface, error)
	// Router returns the primary default router.
	Router(ctx context.Context) (netip.Addr, bool)
	// Reachable reports whether addr answers on the LAN.
	Reachable(ctx context.Context, addr netip.Addr) bool
}

// SystemNet returns the NetInfo of this Mac.
func SystemNet() NetInfo { return &systemNet{} }

type systemNet struct {
	mu      sync.Mutex
	kinds   map[string]string
	kindsAt time.Time
}

// Virtual interfaces that never carry the LAN: tunnels, AWDL, VM bridges, the Personal Hotspot access point.
var skipPrefixes = []string{"lo", "utun", "awdl", "llw", "gif", "stf", "anpi", "ipsec", "ppp", "bridge", "vmenet", "ap"}

func skipInterface(ifc net.Interface) bool {
	if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 {
		return true
	}
	for _, p := range skipPrefixes {
		if strings.HasPrefix(ifc.Name, p) {
			return true
		}
	}
	return false
}

func (s *systemNet) Interfaces(ctx context.Context) ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	routers, _ := defaultRoutes()
	var out []Interface
	for _, ifc := range ifs {
		if skipInterface(ifc) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		var v4, v4ll netip.Addr
		v6 := []string{}
		for _, a := range addrs {
			pfx, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(pfx.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			switch {
			case ip.Is4() && ip.IsLinkLocalUnicast():
				if !v4ll.IsValid() {
					v4ll = ip
				}
			case ip.Is4() && ip.IsGlobalUnicast():
				if !v4.IsValid() {
					v4 = ip
				}
			case ip.Is6() && ip.IsGlobalUnicast():
				v6 = append(v6, ip.String())
			}
		}
		if !v4.IsValid() {
			v4 = v4ll
		}
		if !v4.IsValid() && len(v6) == 0 {
			continue
		}
		it := Interface{Name: ifc.Name, Kind: s.kind(ctx, ifc.Name), IPv6: v6, Index: ifc.Index}
		if v4.IsValid() {
			it.IPv4 = ptr(v4.String())
		}
		if len(ifc.HardwareAddr) > 0 {
			it.MAC = ifc.HardwareAddr.String()
		}
		for _, r := range routers {
			if r.index == ifc.Index {
				it.Router = ptr(r.gateway.String())
				break
			}
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b Interface) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *systemNet) kind(ctx context.Context, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.kinds[name]; !ok && time.Since(s.kindsAt) > time.Minute {
		s.kinds = hardwarePorts(ctx)
		s.kindsAt = time.Now()
	}
	if k, ok := s.kinds[name]; ok {
		return k
	}
	return guessKind(name)
}

func guessKind(name string) string {
	switch {
	case strings.HasPrefix(name, "wl"):
		return KindWiFi
	case strings.HasPrefix(name, "eth"):
		return KindEthernet
	}
	return KindOther
}

// portKind maps a macOS hardware port name ("Wi-Fi", "Ethernet", "USB 10/100/1000 LAN") to an interface kind.
func portKind(port string) string {
	p := strings.ToLower(port)
	switch {
	case strings.Contains(p, "wi-fi") || strings.Contains(p, "airport"):
		return KindWiFi
	case strings.Contains(p, "bridge"):
		return KindOther
	case strings.Contains(p, "ethernet") || strings.Contains(p, "lan"):
		return KindEthernet
	}
	return KindOther
}

// parseHardwarePorts reads `networksetup -listallhardwareports` output into device → kind.
func parseHardwarePorts(out string) map[string]string {
	m := map[string]string{}
	var port string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Hardware Port:"); ok {
			port = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "Device:"); ok && port != "" {
			m[strings.TrimSpace(v)] = portKind(port)
			port = ""
		}
	}
	return m
}

func (s *systemNet) Router(ctx context.Context) (netip.Addr, bool) {
	routes, err := defaultRoutes()
	if err != nil || len(routes) == 0 {
		return netip.Addr{}, false
	}
	return routes[0].gateway, true
}

// Reachable pings addr (unprivileged ICMP), then falls back to a TCP connection attempt, where a refusal also proves
// that the host answers.
func (s *systemNet) Reachable(ctx context.Context, addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if addr.Is4() {
		if ok, err := ping(ctx, addr); err == nil {
			return ok
		}
	}
	for _, port := range []string{"53", "80"} {
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addr.String(), port))
		if err == nil {
			c.Close()
			return true
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return false
}

// ping sends one ICMP echo over a datagram ICMP socket. It returns an error when such sockets aren't available.
func ping(ctx context.Context, addr netip.Addr) (bool, error) {
	c, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return false, err
	}
	defer c.Close()
	id := os.Getpid() & 0xffff
	msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: id, Seq: 1, Data: []byte("restock")}}
	b, err := msg.Marshal(nil)
	if err != nil {
		return false, err
	}
	if _, err := c.WriteTo(b, &net.UDPAddr{IP: addr.AsSlice()}); err != nil {
		return false, err
	}
	deadline, _ := ctx.Deadline()
	_ = c.SetReadDeadline(deadline)
	buf := make([]byte, 1500)
	for {
		n, peer, err := c.ReadFrom(buf)
		if err != nil {
			return false, nil
		}
		ua, ok := peer.(*net.UDPAddr)
		if !ok {
			continue
		}
		if pa, ok := netip.AddrFromSlice(ua.IP); !ok || pa.Unmap() != addr {
			continue
		}
		if m, err := icmp.ParseMessage(1, buf[:n]); err == nil && m.Type == ipv4.ICMPTypeEchoReply {
			return true, nil
		}
	}
}

type defaultRoute struct {
	index   int
	gateway netip.Addr
	scoped  bool
}

func ptr[T any](v T) *T { return &v }
