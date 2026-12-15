package lan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

var bonjourName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Patch is a validated LanSettingsPatch; nil fields are left alone.
type Patch struct {
	ShareMode      *string
	OfflineMinutes *int
	AutoDisable    *bool
	Port           *int
	BonjourName    *string
	// FixedAddressConfirmed true records addr, the Mac's current IPv4 address, as reserved; false clears it.
	FixedAddressConfirmed *bool
}

func (p Patch) apply(s Settings, addr string) Settings {
	if p.ShareMode != nil {
		s.ShareMode = *p.ShareMode
	}
	if p.OfflineMinutes != nil {
		s.OfflineMinutes = *p.OfflineMinutes
	}
	if p.AutoDisable != nil {
		s.AutoDisable = *p.AutoDisable
	}
	if p.Port != nil {
		s.Port = *p.Port
	}
	if p.BonjourName != nil {
		s.BonjourName = *p.BonjourName
	}
	if p.FixedAddressConfirmed != nil {
		s.FixedAddressConfirmed, s.FixedAddressIPv4 = *p.FixedAddressConfirmed, nil
		if s.FixedAddressConfirmed {
			s.FixedAddressIPv4 = &addr
		}
	}
	return s
}

// ParsePatch reads a LanSettingsPatch body, rejecting unknown fields and nulls.
func ParsePatch(r *http.Request) (Patch, error) {
	var raw map[string]json.RawMessage
	if err := api.Decode(r, &raw, false); err != nil {
		return Patch{}, err
	}
	if raw == nil {
		return Patch{}, problem.InvalidParams("The body must be a JSON object.")
	}
	var p Patch
	var fe []problem.FieldError
	boolean := func(k string, v json.RawMessage) *bool {
		var b bool
		if isNull(v) || json.Unmarshal(v, &b) != nil {
			fe = append(fe, problem.FieldError{Pointer: "/" + k, Message: "must be a boolean"})
			return nil
		}
		return &b
	}
	integer := func(k string, v json.RawMessage) *int {
		var n int
		if isNull(v) || json.Unmarshal(v, &n) != nil {
			fe = append(fe, problem.FieldError{Pointer: "/" + k, Message: "must be an integer"})
			return nil
		}
		return &n
	}
	str := func(k string, v json.RawMessage) *string {
		var s string
		if isNull(v) || json.Unmarshal(v, &s) != nil {
			fe = append(fe, problem.FieldError{Pointer: "/" + k, Message: "must be a string"})
			return nil
		}
		return &s
	}
	for k, v := range raw {
		switch k {
		case "share_mode":
			p.ShareMode = str(k, v)
		case "auto_disable":
			p.AutoDisable = boolean(k, v)
		case "fixed_address_confirmed":
			p.FixedAddressConfirmed = boolean(k, v)
		case "offline_minutes":
			p.OfflineMinutes = integer(k, v)
		case "port":
			p.Port = integer(k, v)
		case "bonjour_name":
			p.BonjourName = str(k, v)
		default:
			fe = append(fe, problem.FieldError{Pointer: "/" + k, Message: "unknown field"})
		}
	}
	if len(fe) > 0 {
		return Patch{}, problem.InvalidParams("The settings patch is not valid.", fe...)
	}
	return p, nil
}

func isNull(v json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(v), []byte("null")) }

func validate(s Settings) error {
	var fe []problem.FieldError
	switch s.ShareMode {
	case ModeHome, ModeOutage, ModeOff:
	default:
		fe = append(fe, problem.FieldError{Pointer: "/share_mode", Message: "must be home, outage or off"})
	}
	if s.OfflineMinutes < 1 || s.OfflineMinutes > 120 {
		fe = append(fe, problem.FieldError{Pointer: "/offline_minutes", Message: "must be 1..120"})
	}
	if s.Port < 1 || s.Port > 65535 {
		fe = append(fe, problem.FieldError{Pointer: "/port", Message: "must be 1..65535"})
	}
	if !bonjourName.MatchString(s.BonjourName) {
		fe = append(fe, problem.FieldError{Pointer: "/bonjour_name", Message: "must be a DNS label: lowercase letters, digits and inner hyphens, at most 63 characters"})
	}
	if s.FixedAddressConfirmed != (s.FixedAddressIPv4 != nil) {
		fe = append(fe, problem.FieldError{Pointer: "/fixed_address_ipv4", Message: "must be set exactly when the reservation is confirmed"})
	} else if s.FixedAddressIPv4 != nil {
		if a, err := netip.ParseAddr(*s.FixedAddressIPv4); err != nil || !a.Is4() {
			fe = append(fe, problem.FieldError{Pointer: "/fixed_address_ipv4", Message: "must be an IPv4 address"})
		}
	}
	if len(fe) > 0 {
		return problem.InvalidParams("The settings are not valid.", fe...)
	}
	return nil
}

func portError(port int, err error) error {
	return problem.InvalidParams(fmt.Sprintf("Port %d can't be used, and neither can the fallback port: %v", port, err),
		problem.FieldError{Pointer: "/port", Message: "can't be bound"})
}

// Handlers serve the admin LAN operations.
type Handlers struct {
	M *Manager
}

// Mount registers GET /lan, PUT /lan/sharing, PUT /lan/network/home and GET and PATCH /lan/settings under prefix
// (the admin API's "/v1").
func (h Handlers) Mount(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/lan", h.get)
	mux.HandleFunc("PUT "+prefix+"/lan/sharing", h.sharing)
	mux.HandleFunc("PUT "+prefix+"/lan/network/home", h.home)
	mux.HandleFunc("GET "+prefix+"/lan/settings", h.getSettings)
	mux.HandleFunc("PATCH "+prefix+"/lan/settings", h.patchSettings)
}

func (h Handlers) get(w http.ResponseWriter, r *http.Request) {
	api.OK(w, h.M.State(r.Context()))
}

func (h Handlers) sharing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		api.Error(w, r, err)
		return
	}
	if body.Enabled == nil {
		api.Error(w, r, problem.InvalidParams("enabled is required.", problem.FieldError{Pointer: "/enabled", Message: "must be a boolean"}))
		return
	}
	st, err := h.M.SetSharing(r.Context(), *body.Enabled)
	if err != nil {
		api.Error(w, r, problem.Internal(err.Error()))
		return
	}
	api.OK(w, st)
}

func (h Handlers) home(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Home *bool `json:"home"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		api.Error(w, r, err)
		return
	}
	if body.Home == nil {
		api.Error(w, r, problem.InvalidParams("home is required.", problem.FieldError{Pointer: "/home", Message: "must be a boolean"}))
		return
	}
	st, err := h.M.SetHome(r.Context(), *body.Home)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, st)
}

func (h Handlers) getSettings(w http.ResponseWriter, r *http.Request) {
	api.OK(w, h.M.Settings())
}

func (h Handlers) patchSettings(w http.ResponseWriter, r *http.Request) {
	p, err := ParsePatch(r)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	s, err := h.M.UpdateSettings(r.Context(), p)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, s)
}
