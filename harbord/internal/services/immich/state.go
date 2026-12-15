package immich

import (
	"context"
	"crypto/rand"
	"maps"
	"time"
)

// state is what harbord remembers about its Immich, in the KV store under "immich".
type state struct {
	// Secrets are the Postgres and Valkey passwords, made up on first start. Neither is reachable off the stack's
	// internal network; they keep any other container on the Mac out.
	Secrets Secrets `json:"secrets"`
	// AdminEmail and AdminPassword are Immich's administrator account, which Snug Harbor creates. The Mac app keeps a
	// copy of the password in the admin's Keychain.
	AdminEmail    string `json:"admin_email,omitempty"`
	AdminPassword string `json:"admin_password,omitempty"`
	// APIKey is harbord's Immich API key.
	APIKey string `json:"api_key,omitempty"`
	// Configured is set once the one-time server settings (version check off, deletion delay) are applied.
	Configured bool `json:"configured,omitempty"`
	// MapStyle is the light style URL last written to Immich's map setting.
	MapStyle string `json:"map_style,omitempty"`
	// SetupAt is when setup first completed.
	SetupAt *time.Time `json:"setup_at,omitempty"`
	// DataVersion is the Immich version that last ran on the database.
	DataVersion string `json:"data_version,omitempty"`
	// DataImages are the images DataVersion ran from, which a rollback runs again.
	DataImages Images `json:"data_images,omitempty"`
	// Backup is the database dump and volume copy taken before the last version switch.
	Backup *backupInfo `json:"backup,omitempty"`
	// ApprovedVersion is a major upgrade the admin approved.
	ApprovedVersion string `json:"approved_version,omitempty"`
	// Pending is a major upgrade waiting for the admin.
	Pending *pendingUpgrade `json:"pending,omitempty"`
	// RolledBack is set while the admin has gone back to the backed-up version.
	RolledBack *rollback `json:"rolled_back,omitempty"`
	// UserStopped is set while the admin has stopped Immich from Services.
	UserStopped bool `json:"user_stopped,omitempty"`
	// Users maps Snug Harbor's person IDs to their Immich user IDs, for people added while Immich was stocked.
	Users map[string]string `json:"users,omitempty"`
}

// Secrets are the stack's internal passwords.
type Secrets struct {
	DBPassword     string `json:"db_password,omitempty"`
	ValkeyPassword string `json:"valkey_password,omitempty"`
}

type backupInfo struct {
	Version string    `json:"version"`
	At      time.Time `json:"at"`
	Images  Images    `json:"images"`
	// Dump is the pg_dump file; Volume the copy of the Postgres volume's disk image.
	Dump   string `json:"dump,omitempty"`
	Volume string `json:"volume,omitempty"`
}

type pendingUpgrade struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	StockID string    `json:"stock_id"`
	Since   time.Time `json:"since"`
}

type rollback struct {
	// From is the stocked version the admin rolled back from; To is the backed-up version running instead.
	From   string    `json:"from"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	Images Images    `json:"images"`
}

func (st state) clone() state {
	c := st
	c.Users = maps.Clone(st.Users)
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
		s.log.Warn("immich: read state", "err", err)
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

// ensureSecrets makes up the stack's passwords the first time.
func (s *Service) ensureSecrets(ctx context.Context) (state, error) {
	st := s.state(ctx)
	if st.Secrets.DBPassword != "" && st.Secrets.ValkeyPassword != "" {
		return st, nil
	}
	return s.update(ctx, func(st *state) {
		if st.Secrets.DBPassword == "" {
			st.Secrets.DBPassword = randomToken(32)
		}
		if st.Secrets.ValkeyPassword == "" {
			st.Secrets.ValkeyPassword = randomToken(32)
		}
	})
}

const tokenChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomToken returns n random letters and digits: safe in environment variables, URLs and command lines.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = tokenChars[int(b[i])%len(tokenChars)]
	}
	return string(b)
}
