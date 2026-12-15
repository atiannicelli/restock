//go:build darwin && cgo

package bonjour

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func lanAddr(t *testing.T) Addr {
	t.Helper()
	ifs, _ := net.Interfaces()
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLinkLocalUnicast() {
				return Addr{Index: ifi.Index, IP: p.Addr()}
			}
		}
	}
	t.Skip("no LAN IPv4 address")
	return Addr{}
}

func randName(t *testing.T) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "harbor-test-" + hex.EncodeToString(b)
}

func waitStatus(a *Advertiser, ok func(Status) bool) (Status, bool) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st := a.Status(); ok(st) {
			return st, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return a.Status(), false
}

func lookup(t *testing.T, host string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := &net.Resolver{PreferGo: false}
	ips, err := r.LookupHost(ctx, host)
	if err != nil {
		t.Logf("lookup %s: %v", host, err)
	}
	return ips
}

func dnssd(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "/usr/bin/dns-sd", args...).Output()
	return string(out)
}

func TestRegisterResolveAndConflict(t *testing.T) {
	ad := lanAddr(t)
	name := randName(t)
	port := 49152 + int(time.Now().UnixNano()%10000)
	changes := make(chan Status, 32)
	a := New(Options{ServiceName: "Snug Harbor " + name, LocalHostname: "not-" + name, OnChange: func(s Status) { changes <- s }})
	if err := a.Start(name, port, []Addr{ad, {Index: ad.Index, IP: netip.MustParseAddr("::1")}}); err != nil {
		t.Skipf("dns_sd unavailable: %v", err)
	}
	defer a.Stop()
	st, ok := waitStatus(a, func(s Status) bool { return s.Registered })
	if !ok {
		t.Fatalf("not registered: %+v", st)
	}
	if st != (Status{Name: name + ".local", Registered: true}) {
		t.Fatalf("status: %+v", st)
	}
	if ips := lookup(t, name+".local"); !slices.Contains(ips, ad.IP.String()) {
		t.Errorf("resolve %s.local = %v, want %s", name, ips, ad.IP)
	}

	if s := dnssd("-L", "Snug Harbor "+name, serviceType, "local"); !strings.Contains(s, ":"+strconv.Itoa(port)+" ") || !strings.Contains(s, "path=/") {
		t.Errorf("dns-sd -L: %s", s)
	}

	extra := netip.MustParseAddr("192.0.2.77")
	a.Update([]Addr{ad, {Index: ad.Index, IP: extra}})
	if _, ok := waitStatus(a, func(s Status) bool { return s.Registered }); !ok {
		t.Fatalf("not registered after update: %+v", a.Status())
	}
	// getaddrinfo may answer from mDNSResponder's cache, so ask dns-sd, which shows every answer as it arrives.
	if out := dnssd("-G", "v4", name+".local"); !strings.Contains(out, extra.String()) {
		t.Errorf("after update dns-sd -G: %s", out)
	}

	b := New(Options{ServiceName: "Snug Harbor " + name + " b", LocalHostname: "x"})
	if err := b.Start(name, port+1, []Addr{{Index: ad.Index, IP: netip.MustParseAddr("192.0.2.200")}}); err != nil {
		t.Fatal(err)
	}
	defer b.Stop()
	bst, ok := waitStatus(b, func(s Status) bool { return s.Registered })
	switch {
	case !ok:
		t.Errorf("second advertiser never registered: %+v", bst)
	case bst.Name == name+".local":
		t.Logf("mDNSResponder didn't report a local conflict: %+v", bst)
	case bst != (Status{Name: name + "-2.local", Registered: true, Conflict: true}):
		t.Errorf("conflict status: %+v", bst)
	}
	if got := a.Status(); got.Name != name+".local" || !got.Registered {
		t.Errorf("first advertiser after conflict: %+v", got)
	}

	if err := a.Start(name, port+2, []Addr{ad}); err != nil {
		t.Fatal(err)
	}
	if _, ok := waitStatus(a, func(s Status) bool { return s.Registered }); !ok {
		t.Fatalf("restart: %+v", a.Status())
	}
	a.Stop()
	if st := a.Status(); st != (Status{}) {
		t.Errorf("after stop: %+v", st)
	}
	var seen []Status
	for len(changes) > 0 {
		seen = append(seen, <-changes)
	}
	if len(seen) == 0 {
		t.Error("no OnChange calls")
	}
}

func TestSkipOwnHostname(t *testing.T) {
	ad := lanAddr(t)
	name := randName(t)
	a := New(Options{ServiceName: "Snug Harbor " + name, LocalHostname: strings.ToUpper(name)})
	if err := a.Start(name, 49000, []Addr{ad}); err != nil {
		t.Skipf("dns_sd unavailable: %v", err)
	}
	defer a.Stop()
	if st, ok := waitStatus(a, func(s Status) bool { return s.Registered }); !ok || st.Name != name+".local" {
		t.Fatalf("status: %+v", st)
	}
	a.acquire()
	n := len(a.s.records)
	a.release()
	if n != 0 {
		t.Errorf("registered %d address records for the Mac's own name", n)
	}
}

func TestStartInvalid(t *testing.T) {
	a := New(Options{})
	if a.Start("", 80, nil) == nil || a.Start("x", 0, nil) == nil || a.Start("x", 70000, nil) == nil {
		t.Fatal("expected errors")
	}
	if a.Status() != (Status{}) {
		t.Fatal(a.Status())
	}
}
