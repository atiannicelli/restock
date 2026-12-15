# harbord

`harbord` is the Snug Harbor daemon. It keeps the store list, sizes every change before it downloads anything, resupplies items on their schedules, supervises the helper services (kiwix-serve and Ollama) and serves everything through one gateway on the local network. [docs/architecture.md](../docs/architecture.md) describes the design, and the two contracts in [api/](../api) describe its HTTP APIs.

## Building

harbord needs Go 1.23 or later and cgo (it uses SQLite with FTS5 and the Metal and DNS-SD system frameworks).

```sh
make build          # bin/harbord
make test           # unit and end-to-end tests
make vet
make portal build   # embed ../portal/dist (run "npm run build" in ../portal first)
```

Always build with the `sqlite_fts5` tag; the Makefile sets it. Without `make portal`, the binary serves the placeholder page in `internal/web/dist`.

## Dev mode

Dev mode runs the whole daemon as the current user, with no system changes:

```sh
make dev
# or
./bin/harbord --dev --local-manifest ../manifest [--stores /path/to/dir ...]
```

In dev mode harbord:

- keeps its state in a temporary directory (or `--state-dir`) and its logs under it,
- uses a temporary stores dock unless `--stores` names one or more directories,
- listens on unprivileged ports: the gateway on 18080 (fallback 18081) and 12283 for Immich, kiwix-serve on 18701,
  Ollama on 18702, Jellyfin on 18704 and Immich on 18706,
- runs the containers agent for Immich in the current user's Background session, labelled
  `io.github.atiannicelli.snug-harbor.containers.dev`,
- puts the admin socket at `<state-dir>/run/admin.sock` with no group check,
- loads the unsigned repository manifest when given `--local-manifest`.

Open <http://127.0.0.1:18080/> for the portal. Talk to the admin API over the socket:

```sh
curl --unix-socket "$STATE/run/admin.sock" http://harbor/v1/system
```

`--offline` stops all outbound requests, which is how the offline drill and the end-to-end test check that a stowed Mac needs no internet.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--dev` | off | Dev mode (above). |
| `--state-dir` | `/Library/Application Support/SnugHarbor` | Database, manifest cache, run directory. |
| `--log-dir` | `/Library/Logs/SnugHarbor` | Daemon and service logs. |
| `--socket` | `<state-dir>/run/admin.sock` | Admin API Unix socket. |
| `--socket-group` | `admin` | Group allowed to use the socket; `none` turns the check off. |
| `--gateway-port` | 80 (dev 18080) | Gateway port. |
| `--gateway-fallback-port` | 8080 (dev 18081) | Used when the main port can't be bound. |
| `--kiwix-port` | 8701 (dev 18701) | kiwix-serve loopback port. |
| `--ollama-port` | 8702 (dev 18702) | Ollama loopback port. |
| `--jellyfin-port` | 8704 (dev 18704) | Jellyfin loopback port. |
| `--immich-port` | 8706 (dev 18706) | Immich server loopback port. |
| `--photos-port` | 2283 (dev 12283) | LAN port the gateway serves Immich on. |
| `--container` | `/usr/local/bin/container` | Apple's `container` CLI, which runs Immich. |
| `--manifest-url` | the published manifest | Manifest base URL. |
| `--manifest-pubkey` | built in | minisign public key that signs the manifest. |
| `--bundled-manifest` | `../Resources/manifest` next to the binary | Manifest shipped with the app, used until the first sync. |
| `--local-manifest` | none | Load an unsigned repository `catalog/` directory (development). |
| `--stores` | none | Directory to use as a dock in dev mode; repeatable. |
| `--dock-wait` | 5m | How long to wait at boot for docks in the store list. |
| `--offline` | off | Never make outbound requests. |

Every helper binds to 127.0.0.1. The gateway is the only listener that can face the LAN, and only while LAN sharing is on.

## Manifest tools

```sh
harbord manifest keygen --out key            # minisign key pair: key.key and key.pub
harbord manifest build --src ../manifest --out bin/manifest [--key key.key] [--regions ../catalog/regions.json]
harbord manifest verify --dir bin/manifest --pubkey RW...
harbord manifest regions [--geometry=false] [--release 2026-11-18.0] [--out ../catalog/regions.json] [--print-release]
```

`build` reads `items/*.yaml` and `loadouts/*.yaml`, writes `catalog.json` (plus a checked copy of `--regions`), and signs each with a `.minisig`. Schema validation is `scripts/validate_manifest.py` (see `docs/manifest.md`). `verify` takes the bare `RW…` public key line.

`regions` (or `make regions`) builds `catalog/regions.json` from the Overture divisions of the latest release in the STAC manifest. It lists the countries and dependencies (listed as `country`) and their first-level regions, with English and local names, admin level, parent and bounding box. Boxes that cross the antimeridian have west > east. With `--geometry` (the default) each entry also gets a simplified polygon (`--tolerance`, 0.01° by default) that regional extracts clip to; this reads every `division_area` geometry, about 4.6 GB for 2026-11-18.0, and needs the DuckDB spatial extension. `--geometry=false` reads only the attribute columns (a few minutes), and extracts then use the box. The committed file is the box-only build; `.github/workflows/regions.yml` publishes the polygon build to GitHub Pages for each new release. `--print-release` only prints the release that would be used. The builder doesn't estimate extract sizes; stow plan estimates them from the PMTiles directory at stow plan time.

## Layout

| Package | Role |
|---|---|
| `cmd/harbord` | CLI entry point and manifest tools. |
| `internal/daemon` | Wires the components together and runs them. |
| `internal/config`, `store`, `settings`, `events`, `alerts` | Configuration, SQLite state, settings, the event bus and alerts. |
| `internal/manifest`, `manifestsvc` | Manifest loading, signature checks, sync and custom cargo. |
| `internal/docks` | Dock discovery, adoption and free space. |
| `internal/stowplan` | Size resolution and the stow plan (footprint, peak, reserve, fit, suggestions). |
| `internal/scheduler`, `pipeline` | Schedules, the job queue and the resupply pipeline (stage, verify, activate, roll back). |
| `internal/download`, `adapters/*`, `pmtiles`, `overture` | Resumable downloads and the source adapters. |
| `internal/supervisor`, `services/*` | Child process supervision, kiwix-serve, maps and Ollama. |
| `internal/search` | Offline place and address search (SQLite FTS5 and R*Tree). |
| `internal/ask`, `documents`, `ollamaapi` | The Ask chat, its tools and uploaded documents. |
| `internal/gateway`, `portalapi`, `web` | The gateway, the portal API and the embedded portal. |
| `internal/lan`, `connectivity`, `bonjour` | LAN sharing, the connectivity monitor and `harbor.local`. |
| `internal/adminapi`, `seaworthy` | The admin API and the seaworthiness checks. |

[docs/spikes.md](docs/spikes.md) lists the checks that need root and can't run in CI.
