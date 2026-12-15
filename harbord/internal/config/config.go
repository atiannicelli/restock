// Package config holds harbord's command-line configuration and the paths derived from it.
package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	ProdStateDir = "/Library/Application Support/SnugHarbor"
	ProdLogDir   = "/Library/Logs/SnugHarbor"

	DefaultCatalogURL = "https://atiannicelli.github.io/snug-harbor/catalog/v1/"

	DefaultGatewayPort         = 80
	DefaultGatewayFallbackPort = 8080
	DefaultKiwixPort           = 8701
	DefaultOllamaPort          = 8702
	DefaultJellyfinPort        = 8704
	DefaultImmichPort          = 8706
	// DefaultPhotosPort is the LAN port the gateway serves Immich on: Immich can't run under a path prefix.
	DefaultPhotosPort = 2283

	DevGatewayPort  = 18080
	DevKiwixPort    = 18701
	DevOllamaPort   = 18702
	DevJellyfinPort = 18704
	DevImmichPort   = 18706
	DevPhotosPort   = 12283
)

// Version is set at build time with -ldflags "-X .../config.Version=...".
var Version = "0.1.0-dev"

// Commit is the source commit, set at build time like Version.
var Commit = ""

// CatalogPublicKey is the minisign public key the published catalog is signed with, set at build time with
// -ldflags "-X .../config.CatalogPublicKey=RW...". When empty, only the bundled or local catalog is used.
var CatalogPublicKey = ""

type Config struct {
	Dev bool

	StateDir string
	LogDir   string
	Socket   string

	// SocketGroup is the group allowed on the admin socket. Empty disables the peer check (dev mode).
	SocketGroup string

	GatewayPort         int
	GatewayFallbackPort int
	KiwixPort           int
	OllamaPort          int
	JellyfinPort        int
	ImmichPort          int
	PhotosPort          int

	// ContainerPath is Apple's container CLI, which runs Immich.
	ContainerPath string

	// BindHost is the loopback address helpers and the loopback gateway bind to.
	BindHost string

	CatalogURL       string
	CatalogPublicKey string
	// BundledCatalog is a directory with catalog.json(.minisig) and regions.json(.minisig) shipped with the app.
	BundledCatalog string
	// LocalCatalog is a repository catalog/ directory of YAML items and kits, loaded unsigned (development).
	LocalCatalog string

	// Stockpiles are directories used as volumes in dev mode instead of mounted APFS volumes.
	Stockpiles []string

	VolumeWait time.Duration

	// Offline makes harbord behave as if the internet were gone: no outbound requests at all.
	Offline bool

	// ConnectivityProbes overrides the internet probe URLs.
	ConnectivityProbes []string
}

type stringList []string

func (s *stringList) String() string     { return fmt.Sprint(*s) }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// Parse reads flags from args (without the program name).
func Parse(args []string) (*Config, error) {
	c := &Config{}
	fs := flag.NewFlagSet("harbord", flag.ContinueOnError)
	fs.BoolVar(&c.Dev, "dev", false, "run as the current user with a temporary stockpile and unprivileged ports")
	fs.StringVar(&c.StateDir, "state-dir", "", "state directory (default "+ProdStateDir+")")
	fs.StringVar(&c.LogDir, "log-dir", "", "log directory (default "+ProdLogDir+")")
	fs.StringVar(&c.Socket, "socket", "", "admin socket path (default <state-dir>/run/admin.sock)")
	fs.StringVar(&c.SocketGroup, "socket-group", "", "group allowed on the admin socket (default admin, \"none\" to disable; disabled in dev mode)")
	fs.IntVar(&c.GatewayPort, "gateway-port", 0, "gateway port (default 80, dev 18080)")
	fs.IntVar(&c.GatewayFallbackPort, "gateway-fallback-port", 0, "gateway port when the main one can't be bound (default 8080, dev 18081)")
	fs.IntVar(&c.KiwixPort, "kiwix-port", 0, "kiwix-serve loopback port (default 8701, dev 18701)")
	fs.IntVar(&c.OllamaPort, "ollama-port", 0, "ollama loopback port (default 8702, dev 18702)")
	fs.IntVar(&c.JellyfinPort, "jellyfin-port", 0, "jellyfin loopback port (default 8704, dev 18704)")
	fs.IntVar(&c.ImmichPort, "immich-port", 0, "immich server loopback port (default 8706, dev 18706)")
	fs.IntVar(&c.PhotosPort, "photos-port", 0, "LAN port the gateway serves Immich on (default 2283, dev 12283)")
	fs.StringVar(&c.ContainerPath, "container", "/usr/local/bin/container", "Apple's container CLI")
	fs.StringVar(&c.CatalogURL, "catalog-url", "", "catalog base URL (default "+DefaultCatalogURL+")")
	fs.StringVar(&c.CatalogPublicKey, "catalog-pubkey", "", "minisign public key for the catalog (overrides the built-in key)")
	fs.StringVar(&c.BundledCatalog, "bundled-catalog", "", "directory with the bundled catalog.json and regions.json (default ../Resources/catalog next to the binary)")
	fs.StringVar(&c.LocalCatalog, "local-catalog", "", "load an unsigned catalog from a repository catalog/ directory (development)")
	var stockpiles stringList
	fs.Var(&stockpiles, "stockpile", "directory to use as a volume in dev mode (repeatable)")
	fs.DurationVar(&c.VolumeWait, "volume-wait", 5*time.Minute, "how long to wait at boot for stock-list volumes")
	fs.BoolVar(&c.Offline, "offline", false, "never make outbound requests")
	var probes stringList
	fs.Var(&probes, "probe-url", "connectivity probe URL (repeatable, replaces the defaults)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	c.Stockpiles = stockpiles
	c.ConnectivityProbes = probes
	if err := c.applyDefaults(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) applyDefaults() error {
	if c.Dev {
		if c.StateDir == "" {
			dir, err := os.MkdirTemp("", "harbord-dev-")
			if err != nil {
				return err
			}
			c.StateDir = dir
		}
		if c.LogDir == "" {
			c.LogDir = filepath.Join(c.StateDir, "logs")
		}
		if len(c.Stockpiles) == 0 {
			c.Stockpiles = []string{filepath.Join(c.StateDir, "stockpile")}
		}
		setInt(&c.GatewayPort, DevGatewayPort)
		setInt(&c.GatewayFallbackPort, DevGatewayPort+1)
		setInt(&c.KiwixPort, DevKiwixPort)
		setInt(&c.OllamaPort, DevOllamaPort)
		setInt(&c.JellyfinPort, DevJellyfinPort)
		setInt(&c.ImmichPort, DevImmichPort)
		setInt(&c.PhotosPort, DevPhotosPort)
		if c.VolumeWait == 5*time.Minute {
			c.VolumeWait = 0
		}
	} else {
		if c.StateDir == "" {
			c.StateDir = ProdStateDir
		}
		if c.LogDir == "" {
			c.LogDir = ProdLogDir
		}
		if c.SocketGroup == "" {
			c.SocketGroup = "admin"
		}
		setInt(&c.GatewayPort, DefaultGatewayPort)
		setInt(&c.GatewayFallbackPort, DefaultGatewayFallbackPort)
		setInt(&c.KiwixPort, DefaultKiwixPort)
		setInt(&c.OllamaPort, DefaultOllamaPort)
		setInt(&c.JellyfinPort, DefaultJellyfinPort)
		setInt(&c.ImmichPort, DefaultImmichPort)
		setInt(&c.PhotosPort, DefaultPhotosPort)
	}
	if c.SocketGroup == "none" {
		c.SocketGroup = ""
	}
	if c.Socket == "" {
		c.Socket = filepath.Join(c.StateDir, "run", "admin.sock")
	}
	if c.CatalogURL == "" {
		c.CatalogURL = DefaultCatalogURL
	}
	if c.CatalogPublicKey == "" {
		c.CatalogPublicKey = CatalogPublicKey
	}
	if c.BundledCatalog == "" {
		if exe, err := os.Executable(); err == nil {
			c.BundledCatalog = filepath.Join(filepath.Dir(exe), "..", "Resources", "catalog")
		}
	}
	if c.BindHost == "" {
		c.BindHost = "127.0.0.1"
	}
	if c.ContainerPath == "" {
		c.ContainerPath = "/usr/local/bin/container"
	}
	for _, p := range []int{c.GatewayPort, c.GatewayFallbackPort, c.KiwixPort, c.OllamaPort, c.JellyfinPort, c.ImmichPort, c.PhotosPort} {
		if p <= 0 || p > 65535 {
			return errors.New("ports must be between 1 and 65535")
		}
	}
	return nil
}

func setInt(p *int, v int) {
	if *p == 0 {
		*p = v
	}
}

func (c *Config) RunDir() string             { return filepath.Join(c.StateDir, "run") }
func (c *Config) DBPath() string             { return filepath.Join(c.StateDir, "harbord.db") }
func (c *Config) CatalogDir() string         { return filepath.Join(c.StateDir, "catalog") }
func (c *Config) KiwixDir() string           { return filepath.Join(c.StateDir, "kiwix") }
func (c *Config) KiwixLibrary() string       { return filepath.Join(c.KiwixDir(), "library.xml") }
func (c *Config) MapStylesDir() string       { return filepath.Join(c.StateDir, "maps", "styles") }
func (c *Config) PidFile(name string) string { return filepath.Join(c.RunDir(), name+".pid") }
func (c *Config) LogFile(name string) string { return filepath.Join(c.LogDir, name+".log") }
func (c *Config) KiwixAddr() string          { return c.BindHost + ":" + strconv.Itoa(c.KiwixPort) }
func (c *Config) OllamaAddr() string         { return c.BindHost + ":" + strconv.Itoa(c.OllamaPort) }
func (c *Config) JellyfinAddr() string       { return c.BindHost + ":" + strconv.Itoa(c.JellyfinPort) }
func (c *Config) ImmichAddr() string         { return c.BindHost + ":" + strconv.Itoa(c.ImmichPort) }

// JellyfinDir holds Jellyfin's data and configuration; JellyfinBackupsDir its copies from before a version change.
func (c *Config) JellyfinDir() string        { return filepath.Join(c.StateDir, "jellyfin") }
func (c *Config) JellyfinBackupsDir() string { return filepath.Join(c.StateDir, "jellyfin-backups") }

// ImmichDir holds Immich's secrets and machine-learning cache; ImmichBackupsDir the database dump and images from
// before a version change. ContainerAppRoot is the container runtime's own state: unpacked images, the Postgres
// volume and the guest kernel. ContainersRunDir holds the container supervisor's socket, readable only by harbord's
// user.
func (c *Config) ImmichDir() string        { return filepath.Join(c.StateDir, "immich") }
func (c *Config) ImmichBackupsDir() string { return filepath.Join(c.StateDir, "immich-backups") }
func (c *Config) ContainerAppRoot() string { return filepath.Join(c.StateDir, "container") }
func (c *Config) ContainersRunDir() string { return filepath.Join(c.RunDir(), "containers") }

// EnsureDirs creates the state and log directories.
func (c *Config) EnsureDirs() error {
	for _, d := range []string{c.StateDir, c.RunDir(), c.CatalogDir(), c.KiwixDir(), c.MapStylesDir(), c.LogDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}
