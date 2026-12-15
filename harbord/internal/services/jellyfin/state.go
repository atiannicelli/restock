package jellyfin

import (
	"context"
	"maps"
	"time"
)

// state is what harbord remembers about its Jellyfin, in the KV store under "jellyfin".
type state struct {
	// AdminUser and AdminPassword are Jellyfin's administrator account, which Snug Harbor creates. The Mac app keeps a
	// copy of the password in the admin's Keychain.
	AdminUser     string `json:"admin_user,omitempty"`
	AdminPassword string `json:"admin_password,omitempty"`
	// APIKey is harbord's Jellyfin API key.
	APIKey string `json:"api_key,omitempty"`
	// HouseholdID is the Jellyfin user of the passwordless Household account.
	HouseholdID string `json:"household_id,omitempty"`
	// Libraries maps each library Snug Harbor created to the folder it last pointed it at. A library missing from
	// Jellyfin but present here was deleted by the admin and is left alone.
	Libraries map[string]string `json:"libraries,omitempty"`
	// Configured is set once the one-time server settings (plugin updates off, VideoToolbox) are applied.
	Configured bool `json:"configured,omitempty"`
	// SetupAt is when setup first completed.
	SetupAt *time.Time `json:"setup_at,omitempty"`
	// DataVersion is the Jellyfin version that last ran on the data folder.
	DataVersion string `json:"data_version,omitempty"`
	// Backup is the copy of the data taken before the last version switch.
	Backup *backupInfo `json:"backup,omitempty"`
	// ApprovedVersion is a major upgrade the admin approved.
	ApprovedVersion string `json:"approved_version,omitempty"`
	// Pending is a major upgrade waiting for the admin.
	Pending *pendingUpgrade `json:"pending,omitempty"`
	// RolledBack is set while the admin has gone back to the backed-up version.
	RolledBack *rollback `json:"rolled_back,omitempty"`
}

type backupInfo struct {
	Version string    `json:"version"`
	At      time.Time `json:"at"`
	// Server is the jellyfin binary's path inside the backup's server folder, or "" when the backup has no server.
	Server string `json:"server,omitempty"`
}

type pendingUpgrade struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	StockID string    `json:"stock_id"`
	Since   time.Time `json:"since"`
}

type rollback struct {
	// From is the stocked version the admin rolled back from; To is the backed-up version running instead.
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

func (st state) clone() state {
	c := st
	c.Libraries = maps.Clone(st.Libraries)
	if st.Backup != nil {
		b := *st.Backup
		c.Backup = &b
	}
	if st.Pending != nil {
		p := *st.Pending
		c.Pending = &p
	}
	if st.RolledBack != nil {
		r := *st.RolledBack
		c.RolledBack = &r
	}
	if st.SetupAt != nil {
		t := *st.SetupAt
		c.SetupAt = &t
	}
	return c
}

func (s *Service) loadLocked(ctx context.Context) error {
	if s.st != nil {
		return nil
	}
	var st state
	if s.kv != nil {
		if _, err := s.kv.GetKV(ctx, stateKey, &st); err != nil {
			return err
		}
	}
	s.st = &st
	return nil
}

// state returns a copy of the stored state, or an empty one if it can't be read.
func (s *Service) state(ctx context.Context) state {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		s.log.Warn("jellyfin: read state", "err", err)
		return state{}
	}
	return s.st.clone()
}

// update applies fn to the state and stores it.
func (s *Service) update(ctx context.Context, fn func(*state)) (state, error) {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return state{}, err
	}
	next := s.st.clone()
	fn(&next)
	if s.kv != nil {
		if err := s.kv.PutKV(context.WithoutCancel(ctx), stateKey, next); err != nil {
			return s.st.clone(), err
		}
	}
	s.st = &next
	return next.clone(), nil
}
