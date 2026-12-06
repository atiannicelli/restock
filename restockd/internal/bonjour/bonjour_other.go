//go:build !darwin || !cgo

package bonjour

import "sync"

// Advertiser is a no-op where dns_sd isn't available.
type Advertiser struct {
	mu   sync.Mutex
	name string
}

// New returns a stopped Advertiser.
func New(o Options) *Advertiser { return &Advertiser{} }

// Start records the name and returns ErrUnsupported.
func (a *Advertiser) Start(name string, port int, addrs []Addr) error {
	a.mu.Lock()
	a.name = name
	a.mu.Unlock()
	return ErrUnsupported
}

// Update does nothing.
func (a *Advertiser) Update(addrs []Addr) {}

// Stop forgets the name.
func (a *Advertiser) Stop() {
	a.mu.Lock()
	a.name = ""
	a.mu.Unlock()
}

// Status reports the requested name as unregistered.
func (a *Advertiser) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.name == "" {
		return Status{}
	}
	return Status{Name: Host(a.name)}
}
