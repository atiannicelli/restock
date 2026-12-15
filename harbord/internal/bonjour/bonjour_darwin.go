//go:build darwin && cgo

package bonjour

/*
#include <stdint.h>
#include <stdlib.h>
#include <dns_sd.h>

int rsRegisterService(DNSServiceRef conn, DNSServiceRef *out, const char *name, const char *type, uint16_t port,
                      const void *txt, uint16_t txtLen, uintptr_t ctx);
int rsRegisterRecord(DNSServiceRef conn, DNSRecordRef *out, uint32_t ifIndex, const char *fullname, uint16_t rrtype,
                     uint16_t rdlen, const void *rdata, uint32_t ttl, uintptr_t ctx);
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime/cgo"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

const errNameConflict = -65548

// Advertiser registers the service and the host's address records over one shared mDNSResponder connection.
// Every dns_sd call happens while holding lock, a one-slot channel that the poll loop can abandon when stopped.
type Advertiser struct {
	o     Options
	lock  chan struct{}
	s     *session
	want  want
	gen   int
	retry *time.Timer
	local *string
	n     notifier
}

type want struct {
	name  string
	port  int
	addrs []Addr
}

type session struct {
	a       *Advertiser
	conn    C.DNSServiceRef
	h       cgo.Handle
	fd      int
	wake    [2]int
	stop    chan struct{}
	done    chan struct{}
	svcOK   bool
	n       int
	host    string
	skip    bool
	failed  bool
	records map[Addr]*record
}

type record struct {
	s    *session
	addr Addr
	ref  C.DNSRecordRef
	h    cgo.Handle
	ok   bool
}

// New returns a stopped Advertiser.
func New(o Options) *Advertiser {
	o.defaults()
	a := &Advertiser{o: o, lock: make(chan struct{}, 1)}
	a.n.fn = o.OnChange
	return a
}

func (a *Advertiser) acquire() { a.lock <- struct{}{} }
func (a *Advertiser) release() { <-a.lock }

// Start (re)registers name.local and the service on port. If mDNSResponder can't be reached it returns the error
// and keeps retrying in the background until Stop.
func (a *Advertiser) Start(name string, port int, addrs []Addr) error {
	if name == "" || port <= 0 || port > 65535 {
		return fmt.Errorf("bonjour: invalid name %q or port %d", name, port)
	}
	a.acquire()
	defer a.release()
	a.stopLocked()
	a.want = want{name: name, port: port, addrs: slices.Clone(addrs)}
	err := a.startLocked()
	a.refreshLocked()
	return err
}

// Update replaces the published addresses, keeping records that didn't change.
func (a *Advertiser) Update(addrs []Addr) {
	a.acquire()
	defer a.release()
	if a.want.name == "" {
		return
	}
	a.want.addrs = slices.Clone(addrs)
	if s := a.s; s != nil && !s.failed && !s.skip {
		s.sync(addrs)
	}
	a.refreshLocked()
}

// Stop deregisters everything.
func (a *Advertiser) Stop() {
	a.acquire()
	defer a.release()
	a.stopLocked()
	a.want = want{}
	a.refreshLocked()
}

// Status reports the name in use and whether mDNSResponder confirmed it.
func (a *Advertiser) Status() Status { return a.n.get() }

func (a *Advertiser) stopLocked() {
	a.gen++
	if a.retry != nil {
		a.retry.Stop()
		a.retry = nil
	}
	if s := a.s; s != nil {
		a.s = nil
		s.close()
	}
}

func (a *Advertiser) startLocked() error {
	var conn C.DNSServiceRef
	if e := C.DNSServiceCreateConnection(&conn); e != 0 {
		a.retryLocked()
		return dnsError("connect", e)
	}
	s := &session{a: a, conn: conn, stop: make(chan struct{}), done: make(chan struct{}), n: 1, records: map[Addr]*record{}}
	s.fd = int(C.DNSServiceRefSockFD(conn))
	if err := unix.Pipe(s.wake[:]); err != nil {
		C.DNSServiceRefDeallocate(conn)
		return fmt.Errorf("bonjour: %w", err)
	}
	s.h = cgo.NewHandle(s)
	if err := s.registerService(); err != nil {
		s.release()
		return err
	}
	s.setHost()
	a.s = s
	go s.loop()
	return nil
}

func (a *Advertiser) retryLocked() {
	gen := a.gen
	a.retry = time.AfterFunc(retryAfter*time.Second, func() {
		a.acquire()
		defer a.release()
		if gen != a.gen || a.s != nil || a.want.name == "" {
			return
		}
		a.retry = nil
		if err := a.startLocked(); err != nil {
			a.o.Log.Warn("bonjour: retry failed", "err", err)
		}
		a.refreshLocked()
	})
}

func (a *Advertiser) broken(s *session, err error) {
	a.acquire()
	defer a.release()
	if a.s != s {
		return
	}
	a.o.Log.Warn("bonjour: lost mDNSResponder connection", "err", err)
	a.s = nil
	s.close()
	a.retryLocked()
	a.refreshLocked()
}

func (a *Advertiser) localHostname() string {
	if a.local == nil {
		h := a.o.LocalHostname
		if h == "" {
			h = sysinfo.Get().LocalHostname
		}
		a.local = &h
	}
	return *a.local
}

func (a *Advertiser) refreshLocked() {
	var st Status
	if a.want.name != "" {
		st.Name = Host(a.want.name)
	}
	if s := a.s; s != nil {
		st.Name = Host(s.host)
		st.Conflict = s.n > 1
		st.Registered = s.svcOK && !s.failed
		for _, r := range s.records {
			st.Registered = st.Registered && r.ok
		}
	}
	a.n.set(st)
}

func (s *session) registerService() error {
	name := C.CString(s.a.o.ServiceName)
	defer C.free(unsafe.Pointer(name))
	typ := C.CString(serviceType)
	defer C.free(unsafe.Pointer(typ))
	txt := C.CBytes([]byte(txtRecord))
	defer C.free(txt)
	var ref C.DNSServiceRef
	if e := C.rsRegisterService(s.conn, &ref, name, typ, C.uint16_t(s.a.want.port), txt, C.uint16_t(len(txtRecord)), C.uintptr_t(s.h)); e != 0 {
		return dnsError("register service", e)
	}
	return nil
}

func (s *session) setHost() {
	s.host = Suffixed(s.a.want.name, s.n)
	s.skip = strings.EqualFold(s.host, s.a.localHostname())
	if !s.skip {
		s.sync(s.a.want.addrs)
	}
}

func (s *session) sync(addrs []Addr) {
	keep := map[Addr]bool{}
	for _, ad := range addrs {
		ad.IP = ad.IP.Unmap().WithZone("")
		// IPv4 link-local stays: with the router gone, self-assigned 169.254 addresses may be all the LAN has.
		if ad.IP.IsValid() && !ad.IP.IsLoopback() && !ad.IP.IsUnspecified() && !ad.IP.IsMulticast() &&
			!(ad.IP.Is6() && ad.IP.IsLinkLocalUnicast()) {
			keep[ad] = true
		}
	}
	for ad, r := range s.records {
		if !keep[ad] {
			s.remove(r)
		}
	}
	for ad := range keep {
		if s.records[ad] == nil {
			if err := s.add(ad); err != nil {
				s.a.o.Log.Warn("bonjour: address record", "name", Host(s.host), "ip", ad.IP, "err", err)
			}
		}
	}
}

func (s *session) add(ad Addr) error {
	full := C.CString(s.host + ".local.")
	defer C.free(unsafe.Pointer(full))
	rdata := ad.IP.AsSlice()
	rrtype := C.uint16_t(1)
	if ad.IP.Is6() {
		rrtype = 28
	}
	p := C.CBytes(rdata)
	defer C.free(p)
	r := &record{s: s, addr: ad}
	r.h = cgo.NewHandle(r)
	var ref C.DNSRecordRef
	if e := C.rsRegisterRecord(s.conn, &ref, C.uint32_t(ad.Index), full, rrtype, C.uint16_t(len(rdata)), p, ttl, C.uintptr_t(r.h)); e != 0 {
		r.h.Delete()
		return dnsError("register record", e)
	}
	r.ref = ref
	s.records[ad] = r
	return nil
}

func (s *session) remove(r *record) {
	C.DNSServiceRemoveRecord(s.conn, r.ref, 0)
	r.h.Delete()
	delete(s.records, r.addr)
}

func (s *session) onService(code int, name string) {
	if code == 0 {
		s.svcOK = true
		s.a.o.Log.Info("bonjour: service registered", "service", name, "port", s.a.want.port)
	} else {
		s.svcOK = false
		s.a.o.Log.Warn("bonjour: service registration failed", "err", errName(code))
	}
	s.a.refreshLocked()
}

func (s *session) onRecord(r *record, code int) {
	switch code {
	case 0:
		if !r.ok {
			s.a.o.Log.Debug("bonjour: address registered", "name", Host(s.host), "ip", r.addr.IP)
		}
		r.ok = true
	case errNameConflict:
		s.a.o.Log.Info("bonjour: name in use on the network", "name", Host(s.host))
		for _, r := range s.records {
			s.remove(r)
		}
		s.n++
		if s.n > s.a.o.MaxSuffix {
			s.n = s.a.o.MaxSuffix
			s.failed = true
			s.a.o.Log.Error("bonjour: no free name", "base", s.a.want.name)
			break
		}
		s.setHost()
	default:
		r.ok = false
		s.a.o.Log.Warn("bonjour: address record failed", "name", Host(s.host), "ip", r.addr.IP, "err", errName(code))
	}
	s.a.refreshLocked()
}

func (s *session) loop() {
	defer close(s.done)
	fds := []unix.PollFd{{Fd: int32(s.fd), Events: unix.POLLIN}, {Fd: int32(s.wake[0]), Events: unix.POLLIN}}
	for {
		fds[0].Revents, fds[1].Revents = 0, 0
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			go s.a.broken(s, err)
			return
		}
		if fds[1].Revents != 0 {
			return
		}
		if fds[0].Revents == 0 {
			continue
		}
		select {
		case s.a.lock <- struct{}{}:
		case <-s.stop:
			return
		}
		var e C.DNSServiceErrorType
		if readable(s.fd) {
			e = C.DNSServiceProcessResult(s.conn)
		}
		s.a.release()
		if e != 0 {
			go s.a.broken(s, dnsError("process", e))
			return
		}
	}
}

// readable re-checks the socket under the lock so DNSServiceProcessResult never blocks.
func readable(fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0
}

// close stops the loop and releases the connection; the caller holds the lock.
func (s *session) close() {
	close(s.stop)
	_, _ = unix.Write(s.wake[1], []byte{0})
	<-s.done
	s.release()
}

func (s *session) release() {
	C.DNSServiceRefDeallocate(s.conn)
	for _, r := range s.records {
		r.h.Delete()
	}
	s.records = map[Addr]*record{}
	s.h.Delete()
	unix.Close(s.wake[0])
	unix.Close(s.wake[1])
}

//export goServiceReply
func goServiceReply(h C.uintptr_t, code C.int, name *C.char) {
	cgo.Handle(h).Value().(*session).onService(int(code), C.GoString(name))
}

//export goRecordReply
func goRecordReply(h C.uintptr_t, code C.int) {
	r := cgo.Handle(h).Value().(*record)
	r.s.onRecord(r, int(code))
}

func dnsError(op string, e C.DNSServiceErrorType) error {
	return fmt.Errorf("bonjour: %s: %s", op, errName(int(e)))
}

func errName(code int) string {
	switch code {
	case -65537:
		return "unknown error"
	case -65538:
		return "no such name"
	case -65539:
		return "no memory"
	case -65540:
		return "bad parameter"
	case -65548:
		return "name conflict"
	case -65555:
		return "not authorised"
	case -65563:
		return "mDNSResponder not running"
	case -65569:
		return "connection defunct"
	case -65570:
		return "denied by policy"
	}
	return fmt.Sprintf("dns_sd error %d", code)
}
