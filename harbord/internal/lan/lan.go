// Package lan manages LAN sharing: the switch, automatic sharing on home networks (always, or only while the internet
// is down), the settings, and the gateway's LAN side and Bonjour names that follow them.
package lan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/bonjour"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/connectivity"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/gateway"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Who turned sharing on (LanState.enabled_by).
const (
	ByUser = "user"
	ByAuto = "auto"
)

// Share modes (LanSettings.share_mode): when sharing turns on by itself. Networks not marked as home never share by
// themselves.
const (
	// ModeHome shares whenever the Mac is on a network marked as home.
	ModeHome = "home"
	// ModeOutage shares on a home network once the internet has been down for offline_minutes.
	ModeOutage = "outage"
	// ModeOff shares only when the user turns sharing on.
	ModeOff = "off"
)

// KV keys.
const (
	settingsKey = "lan.settings"
	sharingKey  = "lan.sharing"
	homeKey     = "lan.home_networks"
)

// Gateway is the part of *gateway.Gateway the manager drives.
type Gateway interface {
	SetLAN(on bool) error
	SetPort(port int) error
	Port() int
	ActiveClients(window time.Duration) int
}

// Advertiser is the part of *bonjour.Advertiser the manager drives.
type Advertiser interface {
	Start(name string, port int, addrs []bonjour.Addr) error
	Update(addrs []bonjour.Addr)
	Stop()
	Status() bonjour.Status
}

// Connectivity is the part of *connectivity.Monitor the manager follows.
type Connectivity interface {
	Subscribe(fn func(prev, cur connectivity.Status)) (cancel func())
	SetAutoShareAt(fn func(connectivity.Status) *time.Time)
	Status() connectivity.Status
}

// KV persists settings and the sharing switch (*store.DB).
type KV interface {
	GetKV(ctx context.Context, key string, v any) (bool, error)
	PutKV(ctx context.Context, key string, v any) error
}

// Settings is the admin LanSettings schema.
type Settings struct {
	ShareMode      string `json:"share_mode"`
	OfflineMinutes int    `json:"offline_minutes"`
	AutoDisable    bool   `json:"auto_disable"`
	Port           int    `json:"port"`
	BonjourName    string `json:"bonjour_name"`
	// FixedAddressConfirmed records that the router reserves FixedAddressIPv4 for this Mac.
	FixedAddressConfirmed bool    `json:"fixed_address_confirmed"`
	FixedAddressIPv4      *string `json:"fixed_address_ipv4"`
}

// DefaultSettings returns the contract defaults with the configured gateway port.
func DefaultSettings(cfg *config.Config) Settings {
	s := Settings{ShareMode: ModeHome, OfflineMinutes: 5, Port: 80, BonjourName: "harbor"}
	if cfg != nil && cfg.GatewayPort > 0 {
		s.Port = cfg.GatewayPort
	}
	return s
}

// storedSettings reads saved settings, including auto_enable from before share_mode. auto_enable was on by default
// and meant "share on home networks during an outage"; the new default for that case is to share on home networks
// all the time, so true becomes ModeHome and false becomes ModeOff.
type storedSettings struct {
	Settings
	AutoEnable *bool `json:"auto_enable,omitempty"`
}

func (s storedSettings) migrate() Settings {
	out := s.Settings
	if out.ShareMode == "" {
		out.ShareMode = ModeHome
		if s.AutoEnable != nil && !*s.AutoEnable {
			out.ShareMode = ModeOff
		}
	}
	return out
}

// HomeNetwork is a network the user marked as home. Automatic sharing only happens on these.
type HomeNetwork struct {
	ID        string    `json:"id"`
	Subnet    string    `json:"subnet"`
	RouterMAC string    `json:"router_mac"`
	MarkedAt  time.Time `json:"marked_at"`
}

// Network is the admin LanNetwork schema: the current network and whether it is marked as home.
type Network struct {
	connectivity.Network
	Home bool `json:"home"`
}

// State is the admin LanState schema.
type State struct {
	Sharing       bool                     `json:"sharing"`
	EnabledBy     *string                  `json:"enabled_by"`
	EnabledAt     *time.Time               `json:"enabled_at"`
	Port          int                      `json:"port"`
	URLs          []string                 `json:"urls"`
	Bonjour       bonjour.Status           `json:"bonjour"`
	Interfaces    []connectivity.Interface `json:"interfaces"`
	ActiveClients int                      `json:"active_clients"`
	Network       *Network                 `json:"network"`
}

type sharing struct {
	On        bool       `json:"on"`
	EnabledBy string     `json:"enabled_by,omitempty"`
	EnabledAt *time.Time `json:"enabled_at,omitempty"`
	// NetworkID is the home network automatic sharing was turned on for.
	NetworkID string `json:"network_id,omitempty"`
	// HeldOff is the home network the user turned sharing off on in ModeHome. Sharing stays off there until the
	// user turns it on, the Mac joins another network, or the share mode changes.
	HeldOff string `json:"held_off,omitempty"`
}

// Options configures a Manager. Gateway is required.
type Options struct {
	Config  *config.Config
	KV      KV
	Bus     *events.Bus
	Alerts  alerts.Raiser
	Gateway Gateway
	// Bonjour defaults to a bonjour.Advertiser whose changes publish lan.state.
	Bonjour Advertiser
	// Monitor drives automatic sharing; without it sharing is manual only.
	Monitor Connectivity
	// Net lists the interfaces for LanState. Default connectivity.SystemNet().
	Net connectivity.NetInfo
	// Address returns the Mac's current IPv4 address, recorded when the user confirms a reservation. Defaults to
	// the default-route interface's address from connectivity.PrimaryAddress.
	Address func(ctx context.Context) (string, error)
	// Network identifies the current network. Default connectivity.CurrentNetwork.
	Network func(ctx context.Context) (connectivity.Network, error)
	Clock   connectivity.Clock
	Log     *slog.Logger
}

// Manager owns the sharing switch.
type Manager struct {
	o Options

	mu       sync.Mutex
	settings Settings
	sh       sharing
	homes    []HomeNetwork
	network  *connectivity.Network
	conn     connectivity.Status
	suppress time.Time
	timer    connectivity.Timer
	gen      int
	ifsKey   string
	cancel   func()
	started  bool
}

// New returns a manager with default settings; Start loads the saved ones.
func New(o Options) *Manager {
	if o.Clock == nil {
		o.Clock = connectivity.SystemClock()
	}
	if o.Net == nil {
		o.Net = connectivity.SystemNet()
	}
	if o.Address == nil {
		o.Address = func(ctx context.Context) (string, error) {
			a, err := connectivity.PrimaryAddress(ctx, nil)
			return a.IPv4, err
		}
	}
	if o.Network == nil {
		o.Network = connectivity.CurrentNetwork
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	m := &Manager{settings: DefaultSettings(o.Config)}
	if o.Bonjour == nil {
		o.Bonjour = bonjour.New(bonjour.Options{Log: o.Log, OnChange: func(bonjour.Status) { m.Publish(context.Background()) }})
	}
	m.o = o
	return m
}

// Start loads the saved settings and switch, applies them to the gateway and Bonjour, and follows connectivity.
func (m *Manager) Start(ctx context.Context) error {
	var conn connectivity.Status
	if m.o.Monitor != nil {
		conn = m.o.Monitor.Status()
	}
	network := m.lookupNetwork(ctx)
	m.mu.Lock()
	m.network = network
	if m.started {
		m.mu.Unlock()
		return errors.New("lan: already started")
	}
	m.started = true
	if m.o.KV != nil {
		s := storedSettings{Settings: m.settings}
		s.ShareMode = ""
		if ok, err := m.o.KV.GetKV(ctx, settingsKey, &s); err != nil {
			m.o.Log.Warn("lan: load settings", "err", err)
		} else if ok {
			if next := s.migrate(); validate(next) == nil {
				m.settings = next
			} else {
				m.o.Log.Warn("lan: saved settings aren't valid; using the defaults")
			}
		}
		var sh sharing
		if ok, err := m.o.KV.GetKV(ctx, sharingKey, &sh); err != nil {
			m.o.Log.Warn("lan: load sharing", "err", err)
		} else if ok {
			m.sh = sh
		}
		if _, err := m.o.KV.GetKV(ctx, homeKey, &m.homes); err != nil {
			m.o.Log.Warn("lan: load home networks", "err", err)
		}
	}
	if err := m.o.Gateway.SetPort(m.settings.Port); err != nil {
		m.o.Log.Warn("lan: gateway port", "port", m.settings.Port, "err", err)
	}
	if m.sh.On {
		if err := m.o.Gateway.SetLAN(true); err != nil {
			m.o.Log.Error("lan: restore sharing", "err", err)
			m.sh = sharing{}
			m.persistLocked(ctx)
		} else {
			m.advertiseLocked(conn.Interfaces)
			m.o.Log.Info("lan: sharing restored", "enabled_by", m.sh.EnabledBy)
		}
	}
	m.conn = conn
	m.ifsKey = ifsKey(conn.Interfaces)
	m.evaluateLocked(ctx)
	m.mu.Unlock()

	if m.o.Monitor != nil {
		m.o.Monitor.SetAutoShareAt(m.AutoShareAt)
		cancel := m.o.Monitor.Subscribe(m.onConnectivity)
		m.mu.Lock()
		m.cancel = cancel
		m.mu.Unlock()
	}
	m.Publish(ctx)
	return nil
}

// Stop stops following connectivity and withdraws Bonjour. The gateway's LAN side is left to the gateway's own
// shutdown, and the saved switch is kept for the next start.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.stopTimerLocked()
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if m.o.Monitor != nil {
		m.o.Monitor.SetAutoShareAt(nil)
	}
	m.o.Bonjour.Stop()
}

// Sharing reports whether LAN sharing is on.
func (m *Manager) Sharing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sh.On
}

// Settings returns the current settings.
func (m *Manager) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// ConfirmedAddress returns the IPv4 address the user confirmed as reserved in the router, or "".
func (m *Manager) ConfirmedAddress() string {
	s := m.Settings()
	if !s.FixedAddressConfirmed || s.FixedAddressIPv4 == nil {
		return ""
	}
	return *s.FixedAddressIPv4
}

// State builds the admin LanState.
func (m *Manager) State(ctx context.Context) State {
	ifs, err := m.o.Net.Interfaces(ctx)
	if err != nil {
		m.o.Log.Warn("lan: interfaces", "err", err)
	}
	return m.state(ifs)
}

func (m *Manager) state(ifs []connectivity.Interface) State {
	m.mu.Lock()
	sh, settings := m.sh, m.settings
	var network *Network
	if m.network != nil {
		network = &Network{Network: *m.network, Home: m.homeLocked()}
	}
	m.mu.Unlock()
	st := State{
		Sharing:       sh.On,
		Port:          m.o.Gateway.Port(),
		Bonjour:       m.o.Bonjour.Status(),
		Interfaces:    slices.Clone(ifs),
		ActiveClients: m.o.Gateway.ActiveClients(gateway.ActiveWindow),
		Network:       network,
	}
	if st.Interfaces == nil {
		st.Interfaces = []connectivity.Interface{}
	}
	if sh.On {
		by := sh.EnabledBy
		st.EnabledBy, st.EnabledAt = &by, sh.EnabledAt
	}
	if st.Bonjour.Name == "" {
		st.Bonjour = bonjour.Status{Name: bonjour.Host(settings.BonjourName)}
	}
	st.URLs = []string{gateway.URL(st.Bonjour.Name, st.Port)}
	for _, i := range ifs {
		if i.IPv4 != nil {
			st.URLs = append(st.URLs, gateway.URL(*i.IPv4, st.Port))
		}
	}
	return st
}

// Publish sends a lan.state event with the current state.
func (m *Manager) Publish(ctx context.Context) {
	if m.o.Bus != nil {
		m.o.Bus.Publish(events.LanState, m.State(ctx))
	}
}

// SetSharing is the user's switch (PUT /lan/sharing). Turning it off while automatic sharing would turn it back on
// holds it off: until the outage ends in ModeOutage, and until the Mac changes network in ModeHome.
func (m *Manager) SetSharing(ctx context.Context, on bool) (State, error) {
	m.mu.Lock()
	var err error
	if on {
		if m.sh.HeldOff != "" {
			m.sh.HeldOff = ""
			m.persistLocked(ctx)
		}
		err = m.enableLocked(ctx, ByUser)
	} else {
		if m.sh.On && m.conn.State == connectivity.Offline {
			m.suppress = m.conn.Since
		}
		err = m.disableLocked(ctx, "turned off")
		if err == nil && m.settings.ShareMode == ModeHome && m.homeLocked() {
			m.sh.HeldOff = m.network.ID
			m.persistLocked(ctx)
		}
		m.evaluateLocked(ctx)
	}
	m.mu.Unlock()
	if err != nil {
		return State{}, err
	}
	m.Publish(ctx)
	return m.State(ctx), nil
}

// SetHome marks or unmarks the current network as home (PUT /lan/network/home). Marking it turns sharing on at once
// in ModeHome, and in ModeOutage when the Mac has been offline for longer than offline_minutes.
func (m *Manager) SetHome(ctx context.Context, home bool) (State, error) {
	network := m.lookupNetwork(ctx)
	m.mu.Lock()
	m.network = network
	if network == nil {
		m.mu.Unlock()
		return State{}, problem.Conflict("network_unknown",
			"This network can't be identified: the Mac has no default router, or the router's MAC address isn't known yet.")
	}
	homes := slices.DeleteFunc(slices.Clone(m.homes), func(h HomeNetwork) bool { return h.ID == network.ID })
	if home {
		homes = append(homes, HomeNetwork{ID: network.ID, Subnet: network.Subnet, RouterMAC: network.RouterMAC,
			MarkedAt: m.o.Clock.Now().UTC().Truncate(time.Second)})
	}
	if m.o.KV != nil {
		if err := m.o.KV.PutKV(ctx, homeKey, homes); err != nil {
			m.mu.Unlock()
			return State{}, err
		}
	}
	m.homes = homes
	m.o.Log.Info("lan: home network", "id", network.ID, "subnet", network.Subnet, "home", home)
	m.evaluateLocked(ctx)
	m.mu.Unlock()
	m.Publish(ctx)
	return m.State(ctx), nil
}

// OnHomeNetwork reports whether the Mac is on a network marked as home.
func (m *Manager) OnHomeNetwork() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.homeLocked()
}

func (m *Manager) homeLocked() bool {
	return m.network != nil && slices.ContainsFunc(m.homes, func(h HomeNetwork) bool { return h.ID == m.network.ID })
}

// lookupNetwork identifies the current network. When the router's MAC address has dropped out of the ARP table but
// the interface, router and subnet are unchanged, the last identification stands.
func (m *Manager) lookupNetwork(ctx context.Context) *connectivity.Network {
	n, err := m.o.Network(ctx)
	if err == nil {
		return &n
	}
	m.mu.Lock()
	prev := m.network
	m.mu.Unlock()
	if errors.Is(err, connectivity.ErrRouterMACUnknown) && prev != nil && prev.Interface == n.Interface &&
		prev.RouterIPv4 == n.RouterIPv4 && prev.Subnet == n.Subnet {
		return prev
	}
	return nil
}

// AutoShareAt is when sharing will switch on by itself for this connectivity result, or nil
// (Connectivity.auto_share_at).
func (m *Manager) AutoShareAt(st connectivity.Status) *time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.autoAtLocked(st)
}

func (m *Manager) autoAtLocked(st connectivity.Status) *time.Time {
	if m.sh.On || !m.homeLocked() {
		return nil
	}
	switch m.settings.ShareMode {
	case ModeHome:
		if m.sh.HeldOff == m.network.ID {
			return nil
		}
		now := m.o.Clock.Now()
		return &now
	case ModeOutage:
		if st.State != connectivity.Offline || st.Since.IsZero() || st.Since.Equal(m.suppress) {
			return nil
		}
		at := st.Since.Add(time.Duration(m.settings.OfflineMinutes) * time.Minute)
		return &at
	}
	return nil
}

func (m *Manager) onConnectivity(_, cur connectivity.Status) {
	ctx := context.Background()
	network := m.lookupNetwork(ctx)
	m.mu.Lock()
	changed := !sameNetwork(m.network, network)
	m.network = network
	m.conn = cur
	if m.evaluateLocked(ctx) {
		changed = true
	}
	if k := ifsKey(cur.Interfaces); k != m.ifsKey {
		m.ifsKey = k
		changed = true
		if m.sh.On {
			m.o.Bonjour.Update(addrs(cur.Interfaces))
		}
	}
	m.mu.Unlock()
	if changed {
		m.Publish(ctx)
	}
}

// evaluateLocked applies automatic sharing to the latest connectivity result and reports whether the switch moved.
func (m *Manager) evaluateLocked(ctx context.Context) bool {
	m.stopTimerLocked()
	st := m.conn
	if m.sh.HeldOff != "" && (m.settings.ShareMode != ModeHome || (m.network != nil && m.network.ID != m.sh.HeldOff)) {
		m.sh.HeldOff = ""
		m.persistLocked(ctx)
	}
	if at := m.autoAtLocked(st); at != nil {
		if d := at.Sub(m.o.Clock.Now()); d > 0 {
			m.gen++
			gen := m.gen
			m.timer = m.o.Clock.AfterFunc(d, func() { m.fire(gen) })
			return false
		}
		if err := m.enableLocked(ctx, ByAuto); err != nil {
			m.o.Log.Error("lan: automatic sharing", "err", err)
			return false
		}
		return true
	}
	why := ""
	switch {
	case !m.sh.On || m.sh.EnabledBy != ByAuto:
	case m.network != nil && m.sh.NetworkID != "" && m.network.ID != m.sh.NetworkID:
		why = "left the home network"
	case m.network != nil && !m.homeLocked():
		why = "network no longer marked as home"
	case m.settings.ShareMode == ModeOff:
		why = "share mode off"
	case m.settings.ShareMode == ModeOutage && st.Up() && m.settings.AutoDisable:
		why = "internet back"
	}
	if why == "" {
		return false
	}
	if err := m.disableLocked(ctx, why); err != nil {
		m.o.Log.Error("lan: automatic sharing off", "err", err)
		return false
	}
	return true
}

func sameNetwork(a, b *connectivity.Network) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (m *Manager) fire(gen int) {
	ctx := context.Background()
	network := m.lookupNetwork(ctx)
	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	m.network = network
	m.timer = nil
	changed := m.evaluateLocked(ctx)
	m.mu.Unlock()
	if changed {
		m.Publish(ctx)
	}
}

func (m *Manager) stopTimerLocked() {
	m.gen++
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
}

func (m *Manager) enableLocked(ctx context.Context, by string) error {
	if m.sh.On {
		if by == ByUser && m.sh.EnabledBy == ByAuto {
			m.sh.EnabledBy, m.sh.NetworkID = ByUser, ""
			m.persistLocked(ctx)
			if m.o.Alerts != nil {
				m.o.Alerts.Resolve(ctx, alerts.SharingAutoEnabled, model.Subject{})
			}
		}
		return nil
	}
	if err := m.o.Gateway.SetLAN(true); err != nil {
		return fmt.Errorf("lan: sharing couldn't start: %w", err)
	}
	now := m.o.Clock.Now().UTC().Truncate(time.Second)
	m.sh = sharing{On: true, EnabledBy: by, EnabledAt: &now}
	if by == ByAuto && m.network != nil {
		m.sh.NetworkID = m.network.ID
	}
	m.stopTimerLocked()
	m.persistLocked(ctx)
	m.advertiseLocked(m.conn.Interfaces)
	m.o.Log.Info("lan: sharing on", "by", by, "port", m.o.Gateway.Port())
	if by == ByAuto && m.settings.ShareMode == ModeOutage && m.o.Alerts != nil {
		name := bonjour.Host(m.settings.BonjourName)
		if st := m.o.Bonjour.Status(); st.Name != "" {
			name = st.Name
		}
		m.o.Alerts.Raise(ctx, alerts.SharingAutoEnabled, alerts.Info, "Sharing turned on",
			fmt.Sprintf("The internet has been down for %d minutes, so Snug Harbor turned on LAN sharing on your home network. Phones and "+
				"laptops on your network can open %s.", m.settings.OfflineMinutes, gateway.URL(name, m.o.Gateway.Port())),
			model.Subject{})
	}
	return nil
}

func (m *Manager) disableLocked(ctx context.Context, why string) error {
	if !m.sh.On {
		return nil
	}
	if err := m.o.Gateway.SetLAN(false); err != nil {
		return fmt.Errorf("lan: sharing couldn't stop: %w", err)
	}
	m.o.Bonjour.Stop()
	m.sh = sharing{}
	m.persistLocked(ctx)
	m.o.Log.Info("lan: sharing off", "why", why)
	if m.o.Alerts != nil {
		m.o.Alerts.Resolve(ctx, alerts.SharingAutoEnabled, model.Subject{})
	}
	return nil
}

func (m *Manager) advertiseLocked(ifs []connectivity.Interface) {
	if ifs == nil {
		ifs, _ = m.o.Net.Interfaces(context.Background())
	}
	if err := m.o.Bonjour.Start(m.settings.BonjourName, m.o.Gateway.Port(), addrs(ifs)); err != nil {
		m.o.Log.Warn("lan: bonjour", "name", m.settings.BonjourName, "err", err)
	}
}

func (m *Manager) persistLocked(ctx context.Context) {
	if m.o.KV == nil {
		return
	}
	if err := m.o.KV.PutKV(ctx, sharingKey, m.sh); err != nil {
		m.o.Log.Warn("lan: save sharing", "err", err)
	}
}

// UpdateSettings applies a validated patch: a new port moves the gateway, a new name re-registers Bonjour, and
// confirming the fixed address records the Mac's current IPv4 address.
func (m *Manager) UpdateSettings(ctx context.Context, p Patch) (Settings, error) {
	var addr string
	if p.FixedAddressConfirmed != nil && *p.FixedAddressConfirmed {
		a, err := m.o.Address(ctx)
		if err != nil || a == "" {
			msg := "can't read this Mac's IPv4 address"
			if err != nil {
				msg += ": " + err.Error()
			}
			return Settings{}, problem.InvalidParams("The fixed address can't be confirmed.",
				problem.FieldError{Pointer: "/fixed_address_confirmed", Message: msg})
		}
		addr = a
	}
	m.mu.Lock()
	next := p.apply(m.settings, addr)
	if err := validate(next); err != nil {
		m.mu.Unlock()
		return Settings{}, err
	}
	prev := m.settings
	if next.Port != prev.Port {
		if err := m.o.Gateway.SetPort(next.Port); err != nil {
			m.mu.Unlock()
			return Settings{}, portError(next.Port, err)
		}
	}
	if m.o.KV != nil {
		if err := m.o.KV.PutKV(ctx, settingsKey, next); err != nil {
			m.mu.Unlock()
			return Settings{}, err
		}
	}
	m.settings = next
	if m.sh.On && (next.Port != prev.Port || next.BonjourName != prev.BonjourName) {
		m.advertiseLocked(m.conn.Interfaces)
	}
	m.evaluateLocked(ctx)
	m.mu.Unlock()
	m.Publish(ctx)
	return next, nil
}

func addrs(ifs []connectivity.Interface) []bonjour.Addr {
	var out []bonjour.Addr
	for _, i := range ifs {
		for _, a := range i.Addrs() {
			out = append(out, bonjour.Addr{Index: i.Index, IP: a})
		}
	}
	return out
}

func ifsKey(ifs []connectivity.Interface) string {
	var b strings.Builder
	for _, i := range ifs {
		fmt.Fprintf(&b, "%s/%d", i.Name, i.Index)
		for _, a := range i.Addrs() {
			b.WriteString(" " + a.String())
		}
		b.WriteString(";")
	}
	return b.String()
}
