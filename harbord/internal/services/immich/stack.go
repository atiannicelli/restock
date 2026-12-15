package immich

import (
	"strconv"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
)

// Container names, the internal network and the Postgres volume.
const (
	ValkeyName   = "immich-valkey"
	PostgresName = "immich-postgres"
	MLName       = "immich-ml"
	ServerName   = "immich-server"
	NetworkName  = "immich-int"
	PGVolume     = "immich-pg"
	// libraryMount is where the server sees the photo library (Immich's IMMICH_MEDIA_LOCATION).
	libraryMount = "/data"
)

// Memory limits, sized in the spike for a 16 GB Mac mini that also runs Ollama: about 5.8 GB together, plus the
// runtime's own VMs.
const (
	valkeyMemory   = "256M"
	postgresMemory = "1G"
	mlMemory       = "2G"
	serverMemory   = "2560M"
)

type stackInput struct {
	Images Images
	// Archive is the stocked images.tar, or "" when the images are already loaded (a rollback).
	Archive string
	VM      *vmEntry
	Library string
	MLCache string
	// Revision is the model revision the stocked immich-ml-models item holds in the cache, as its folder name.
	// Empty when the models aren't stocked, and Immich's own default applies.
	Revision string
	Secrets  Secrets
	Port     int
	TZ       string
}

// buildStack is Immich's docker-compose.yml as a containers.Stack: Valkey, Postgres, machine learning and the
// server, on an internal network, with only the server published, on loopback.
func buildStack(in stackInput) *containers.Stack {
	st := &containers.Stack{
		Network:      &containers.Network{Name: NetworkName, Subnet: "192.168.70.0/24"},
		Volumes:      []containers.Volume{{Name: PGVolume, Size: "20G"}},
		Probe:        "http://127.0.0.1:" + strconv.Itoa(in.Port) + "/api/server/ping",
		StartTimeout: containers.Duration(20 * time.Minute),
	}
	if in.VM != nil {
		st.Kernel = in.VM.kernel
		if len(in.VM.images) > 0 {
			st.Archives = append(st.Archives, containers.Archive{Path: in.VM.archive, Images: in.VM.images})
		}
	}
	if in.Archive != "" {
		st.Archives = append(st.Archives, containers.Archive{Path: in.Archive, Images: in.Images.list()})
	}
	tz := "TZ=" + in.TZ
	mlEnv := []string{
		tz,
		"MACHINE_LEARNING_CACHE_FOLDER=/cache",
		// Never reach for Hugging Face: the models are stocked into the cache.
		"HF_HUB_OFFLINE=1",
	}
	if in.Revision != "" {
		// The revision the immich-ml-models item stocks, whose folder the cached models sit under. Sourced from the
		// stocked item so it can't drift from the cache layout; left unset when no models are stocked.
		mlEnv = append(mlEnv, "MACHINE_LEARNING_MODEL_REVISION="+in.Revision)
	}
	mlEnv = append(mlEnv, "MACHINE_LEARNING_MODEL_TTL=600")
	st.Containers = []containers.Container{
		{
			Name: ValkeyName, Image: in.Images.Valkey, Memory: valkeyMemory, CPUs: 1,
			Args: []string{"valkey-server", "--requirepass", in.Secrets.ValkeyPassword, "--save", "60", "1"},
		},
		{
			Name: PostgresName, Image: in.Images.Postgres, Memory: postgresMemory, CPUs: 2, ShmSize: "128M",
			Env: []string{
				"POSTGRES_PASSWORD=" + in.Secrets.DBPassword,
				"POSTGRES_USER=postgres",
				"POSTGRES_DB=immich",
				"POSTGRES_INITDB_ARGS=--data-checksums",
				// The volume's root holds lost+found, which initdb refuses.
				"PGDATA=/var/lib/postgresql/data/pgdata",
				tz,
			},
			Mounts: []string{PGVolume + ":/var/lib/postgresql/data"},
		},
		{
			Name: MLName, Image: in.Images.ML, Memory: mlMemory, CPUs: 4,
			Env:    mlEnv,
			Mounts: []string{in.MLCache + ":/cache"},
		},
		{
			Name: ServerName, Image: in.Images.Server, Memory: serverMemory, CPUs: 4,
			Env: []string{
				tz,
				"DB_HOSTNAME={{ip:" + PostgresName + "}}",
				"DB_USERNAME=postgres",
				"DB_PASSWORD=" + in.Secrets.DBPassword,
				"DB_DATABASE_NAME=immich",
				"REDIS_HOSTNAME={{ip:" + ValkeyName + "}}",
				"REDIS_PASSWORD=" + in.Secrets.ValkeyPassword,
				"IMMICH_MACHINE_LEARNING_URL=http://{{ip:" + MLName + "}}:3003",
				"IMMICH_MEDIA_LOCATION=" + libraryMount,
				"IMMICH_TELEMETRY_INCLUDE=",
			},
			Mounts:  []string{in.Library + ":" + libraryMount},
			Publish: []string{"127.0.0.1:" + strconv.Itoa(in.Port) + ":2283"},
		},
	}
	return st
}
