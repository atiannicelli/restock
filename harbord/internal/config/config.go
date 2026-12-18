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

	DefaultManifestURL = "https://atiannicelli.github.io/snug-harbor/catalog/v1/"

	DefaultGatewayPort         = 80
	DefaultGatewayFallbackPort = 8080
	DefaultKiwixPort           = 8701
	DefaultOllamaPort          = 8702
	DefaultKolibriPort         = 8703
	DefaultKolibriZipPort      = 8707
	DefaultJellyfinPort        = 8704
	DefaultImmichPort          = 8706
	// DefaultPhotosPort is the LAN port the gateway serves Immich on: Immich can't run under a path prefix.
	DefaultPhotosPort = 2283

	DevGatewayPort    = 18080
	DevKiwixPort      = 18701
	DevOllamaPort     = 18702
	DevKolibriPort    = 18703
	DevKolibriZipPort = 18707
	DevJellyfinPort   = 18704
	DevImmichPort     = 18706
	DevPhotosPort     = 12283
)

// Version is set at build time with -ldflags "-X .../config.Version=...".
var Version = "0.1.0-dev"

// Commit is the source commit, set at build time like Version.
var Commit = ""

// ManifestPublicKey is the minisign public key the published manifest is signed with, set at build time with
// -ldflags "-X .../config.ManifestPublicKey=RW...". When empty, only the bundled or local manifest is used.
var ManifestPublicKey = ""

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
	KolibriPort         int
	KolibriZipPort      int
	JellyfinPort        int
	ImmichPort          int
	PhotosPort          int

	// ContainerPath is Apple's container CLI, which runs Immich.
	ContainerPath string

	// BindHost is the loopback address helpers and the loopback gateway bind to.
	BindHost string

	ManifestURL       string
	ManifestPublicKey string
	// BundledManifest is a directory with catalog.json(.minisig) and regions.json(.minisig) shipped with the app.
	BundledManifest string
	// LocalManifest is a repository catalog/ directory of YAML items and loadouts, loaded unsigned (development).
	LocalManifest string

	// Docks are directories used as docks in dev mode instead of mounted APFS docks.
	Docks []string

	DockWait time.Duration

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
	fs.BoolVar(&c.Dev, "dev", false, "run as the current user with a temporary stores and unprivileged ports")
	fs.StringVar(&c.StateDir, "state-dir", "", "state directory (default "+ProdStateDir+")")
	fs.StringVar(&c.LogDir, "log-dir", "", "log directory (default "+ProdLogDir+")")
	fs.StringVar(&c.Socket, "socket", "", "admin socket path (default <state-dir>/run/admin.sock)")
	fs.StringVar(&c.SocketGroup, "socket-group", "", "group allowed on the admin socket (default admin, \"none\" to disable; disabled in dev mode)")
	fs.IntVar(&c.GatewayPort, "gateway-port", 0, "gateway port (default 80, dev 18080)")
	fs.IntVar(&c.GatewayFallbackPort, "gateway-fallback-port", 0, "gateway port when the main one can't be bound (default 8080, dev 18081)")
	fs.IntVar(&c.KiwixPort, "kiwix-port", 0, "kiwix-serve loopback port (default 8701, dev 18701)")
	fs.IntVar(&c.OllamaPort, "ollama-port", 0, "ollama loopback port (default 8702, dev 18702)")
	fs.IntVar(&c.KolibriPort, "kolibri-port", 0, "kolibri loopback port (default 8703, dev 18703)")
	fs.IntVar(&c.KolibriZipPort, "kolibri-zip-port", 0, "kolibri zipcontent loopback port (default 8707, dev 18707)")
	fs.IntVar(&c.JellyfinPort, "jellyfin-port", 0, "jellyfin loopback port (default 8704, dev 18704)")
	fs.IntVar(&c.ImmichPort, "immich-port", 0, "immich server loopback port (default 8706, dev 18706)")
	fs.IntVar(&c.PhotosPort, "photos-port", 0, "LAN port the gateway serves Immich on (default 2283, dev 12283)")
	fs.StringVar(&c.ContainerPath, "container", "/usr/local/bin/container", "Apple's container CLI")
	fs.StringVar(&c.ManifestURL, "manifest-url", "", "manifest base URL (default "+DefaultManifestURL+")")
	fs.StringVar(&c.ManifestPublicKey, "manifest-pubkey", "", "minisign public key for the manifest (overrides the built-in key)")
	fs.StringVar(&c.BundledManifest, "bundled-manifest", "", "directory with the bundled catalog.json and regions.json (default ../Resources/catalog next to the binary)")
	fs.StringVar(&c.LocalManifest, "local-manifest", "", "load an unsigned manifest from a repository catalog/ directory (development)")
	var docks stringList
	fs.Var(&docks, "dock", "directory to use as a dock in dev mode (repeatable)")
	fs.DurationVar(&c.DockWait, "dock-wait", 5*time.Minute, "how long to wait at boot for stow-list docks")
	fs.BoolVar(&c.Offline, "offline", false, "never make outbound requests")
	var probes stringList
	fs.Var(&probes, "probe-url", "connectivity probe URL (repeatable, replaces the defaults)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	c.Docks = docks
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
		if len(c.Docks) == 0 {
			c.Docks = []string{filepath.Join(c.StateDir, "stores")}
		}
		setInt(&c.GatewayPort, DevGatewayPort)
		setInt(&c.GatewayFallbackPort, DevGatewayPort+1)
		setInt(&c.KiwixPort, DevKiwixPort)
		setInt(&c.OllamaPort, DevOllamaPort)
		setInt(&c.KolibriPort, DevKolibriPort)
		setInt(&c.KolibriZipPort, DevKolibriZipPort)
		setInt(&c.JellyfinPort, DevJellyfinPort)
		setInt(&c.ImmichPort, DevImmichPort)
		setInt(&c.PhotosPort, DevPhotosPort)
		if c.DockWait == 5*time.Minute {
			c.DockWait = 0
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
		setInt(&c.KolibriPort, DefaultKolibriPort)
		setInt(&c.KolibriZipPort, DefaultKolibriZipPort)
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
	if c.ManifestURL == "" {
		c.ManifestURL = DefaultManifestURL
	}
	if c.ManifestPublicKey == "" {
		c.ManifestPublicKey = ManifestPublicKey
	}
	if c.BundledManifest == "" {
		if exe, err := os.Executable(); err == nil {
			c.BundledManifest = filepath.Join(filepath.Dir(exe), "..", "Resources", "catalog")
		}
	}
	if c.BindHost == "" {
		c.BindHost = "127.0.0.1"
	}
	if c.ContainerPath == "" {
		c.ContainerPath = "/usr/local/bin/container"
	}
	for _, p := range []int{c.GatewayPort, c.GatewayFallbackPort, c.KiwixPort, c.OllamaPort, c.KolibriPort, c.KolibriZipPort, c.JellyfinPort, c.ImmichPort, c.PhotosPort} {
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
func (c *Config) DBPath() string             { return filepath.Join(c.StateDir, "harbor.db") }
func (c *Config) ManifestDir() string        { return filepath.Join(c.StateDir, "catalog") }
func (c *Config) KiwixDir() string           { return filepath.Join(c.StateDir, "kiwix") }
func (c *Config) KiwixLibrary() string       { return filepath.Join(c.KiwixDir(), "library.xml") }
func (c *Config) MapStylesDir() string       { return filepath.Join(c.StateDir, "maps", "styles") }
func (c *Config) PidFile(name string) string { return filepath.Join(c.RunDir(), name+".pid") }
func (c *Config) LogFile(name string) string { return filepath.Join(c.LogDir, name+".log") }
func (c *Config) KiwixAddr() string          { return c.BindHost + ":" + strconv.Itoa(c.KiwixPort) }
func (c *Config) OllamaAddr() string         { return c.BindHost + ":" + strconv.Itoa(c.OllamaPort) }
func (c *Config) KolibriAddr() string        { return c.BindHost + ":" + strconv.Itoa(c.KolibriPort) }
func (c *Config) KolibriZipAddr() string     { return c.BindHost + ":" + strconv.Itoa(c.KolibriZipPort) }
func (c *Config) JellyfinAddr() string       { return c.BindHost + ":" + strconv.Itoa(c.JellyfinPort) }
func (c *Config) ImmichAddr() string         { return c.BindHost + ":" + strconv.Itoa(c.ImmichPort) }

// KolibriDir holds Kolibri's home directory (SQLite databases, provisioning config and PEX cache).
func (c *Config) KolibriDir() string { return filepath.Join(c.StateDir, "kolibri") }

// JellyfinDir holds Jellyfin's data and configuration; JellyfinBackupsDir its copies from before a version change.
func (c *Config) JellyfinDir() string        { return filepath.Join(c.StateDir, "jellyfin") }
func (c *Config) JellyfinBackupsDir() string { return filepath.Join(c.StateDir, "jellyfin-backups") }

// ImmichDir holds Immich's secrets and machine-learning cache; ImmichBackupsDir the database dump and images from
// before a version change. ContainerAppRoot is the container runtime's own state: unpacked images, the Postgres
// dock and the guest kernel. ContainersRunDir holds the container supervisor's socket, readable only by harbord's
// user.
func (c *Config) ImmichDir() string        { return filepath.Join(c.StateDir, "immich") }
func (c *Config) ImmichBackupsDir() string { return filepath.Join(c.StateDir, "immich-backups") }
func (c *Config) ContainerAppRoot() string { return filepath.Join(c.StateDir, "container") }
func (c *Config) ContainersRunDir() string { return filepath.Join(c.RunDir(), "containers") }

// EnsureDirs creates the state and log directories.
func (c *Config) EnsureDirs() error {
	for _, d := range []string{c.StateDir, c.RunDir(), c.ManifestDir(), c.KiwixDir(), c.KolibriDir(), c.MapStylesDir(), c.LogDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}
