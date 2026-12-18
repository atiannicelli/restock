# Snug Harbor architecture

This document describes how Snug Harbor is built: the processes, where data lives, how items are stowed and resupplied,
how storage is planned, how maps, search and the AI work, how sharing on the local network works, and how the Mac
recovers on its own after a power cut. The API contracts are in [`api/admin.openapi.yaml`](../api/admin.openapi.yaml)
and [`api/portal.openapi.yaml`](../api/portal.openapi.yaml), and the manifest format is in [manifest.md](manifest.md).

- [Principles](#principles)
- [Overview](#overview)
- [Components](#components)
- [Process model and supervision](#process-model-and-supervision)
- [State and the stores layout](#state-and-the-stores-layout)
- [The resupply pipeline](#the-resupply-pipeline)
- [Storage stow plan](#storage-stow plan)
- [Maps and offline search](#maps-and-offline-search)
- [AI and Ask](#ai-and-ask)
- [Networking and LAN sharing](#networking-and-lan-sharing)
- [Unattended recovery](#unattended-recovery)
- [Security and privacy](#security-and-privacy)
- [The offline guarantee](#the-offline-guarantee)
- [Updates and distribution](#updates-and-distribution)
- [Risks to validate in the MVP spike](#risks-to-validate-in-the-mvp-spike)

## Principles

1. **Offline first.** Once an item is stowed, serving it never needs the internet. The internet is used only to
   stow, resupply, sync the manifest and check connectivity.
2. **Never break what works.** A new version replaces the old one only after it is verified and healthy. A failure at
   any step leaves the working copy live.
3. **Know before you download.** Every change goes through a stow plan that shows what it needs, and the stow plan is
   checked again before every scheduled resupply.
4. **Native and quiet.** Native macOS processes only, no Docker. One daemon supervises everything and runs before
   anyone logs in.
5. **One door to the network.** Every helper listens on `127.0.0.1`. The gateway is the only process that listens on
   the LAN, and only while sharing is on.
6. **From the publisher.** Content is downloaded from its publisher and verified. Snug Harbor never re-hosts it.

## Overview

```mermaid
flowchart LR
  subgraph Mac["Always-on Mac"]
    App["SnugHarbor.app<br/>menu bar"] -- "admin API<br/>Unix socket" --> D["harbord"]
    D --> GW["Gateway"]
    D --> PL["Scheduler and<br/>pipeline"]
    D --> SUP["Supervisor"]
    D --> DB[("State DB")]
    SUP --> K["kiwix-serve"]
    SUP --> O["ollama"]
    SUP --> P2["Jellyfin, Kolibri<br/>Phase 2"]
    PL --> SP[("Stores<br/>docks")]
    K & O & P2 --> SP
  end
  NET(("Publishers")) -. "stowing only" .-> PL
  CAT["Signed manifest"] -. "daily sync" .-> D
  LAN["Phones and laptops"] -- "harbor.local" --> GW
```

The Mac runs one daemon, `harbord`. It keeps the manifest, the store list and the schedules, downloads and verifies
content, supervises the helper servers that serve it, and runs the gateway that the local network talks to. The
menu-bar app is a thin admin client. The portal is a web app embedded in `harbord`.

## Components

| Component | Language | Runs as | Role |
|---|---|---|---|
| `harbord` | Go | LaunchDaemon, user `_harbor` | Manifest sync, store list, schedules, adapters, stow plan, the resupply pipeline, supervision, the gateway, connectivity monitoring, Bonjour, the Ask orchestrator, the admin and portal APIs |
| SnugHarbor.app | Swift (SwiftUI) | The logged-in admin | Menu-bar app: onboarding, manifest browser, store list, stow plan, sharing, seaworthiness, alerts and logs |
| `harbor-helper` | Swift | LaunchDaemon, root, on demand | The few privileged actions: creating the service user, adopting docks, applying `pmset` and firewall settings, installing Apple's `container` runtime. Only the app calls it, over XPC |
| Portal | TypeScript, Vite, MapLibre GL, pmtiles.js | Browser | The LAN web app, embedded in `harbord` with `go:embed`. No CDN, no remote fonts, no remote scripts |
| `kiwix-serve` | C++ (official arm64 build) | Child of `harbord` | Serves ZIM files and their full-text search |
| `ollama` | Go (official arm64 build) | Child of `harbord` | Runs the AI models on the Apple GPU |
| `textutil` | macOS | Run by `harbord` | Converts uploaded DOCX and RTF documents to text for Ask |
| Jellyfin | .NET (official macOS arm64 build), with `ffmpeg` | Child of `harbord` (Phase 2) | Media server for movies, TV, music and audiobooks, with its own accounts and apps |
| Kolibri, Open WebUI | Python | Children of `harbord` (Phase 2) | Learning platform, optional chat UI |
| Apple `container` | Swift (Apple's signed release) | Run by `harbord`'s containers agent (Phase 3) | Runs Linux container images, each in its own lightweight VM, without Docker |
| Immich | Node.js, Python, PostgreSQL, Valkey (official arm64 images) | Containers on Apple `container` (Phase 3) | Photo library and phone photo backup |

Inside `harbord`:

```mermaid
flowchart TB
  ADM["Admin API<br/>Unix socket"] --> CORE["Core services"]
  POR["Portal API"] --> CORE
  CORE --> CS["Manifest sync"]
  CORE --> PF["Pre-flight stow_planner"]
  CORE --> SCH["Scheduler"]
  SCH --> Q["Job queue"]
  Q --> PIPE["Pipeline"]
  PIPE --> AD["Adapters"]
  PIPE --> SUP["Supervisor"]
  CORE --> ASK["Ask orchestrator"]
  CORE --> CON["Connectivity monitor"]
  CON --> GW["Gateway and Bonjour"]
  CORE --> BUS["Event bus"]
  CORE --> DB[("harbor.db")]
```

- **Manifest sync** fetches `catalog.json` and `regions.json` with their minisign signatures, verifies them against the
  public key built into `harbord`, and keeps the last good copy.
- **Stow planner** turns a list of changes into a stow plan per dock (see [Storage
  stow plan](#storage-stow plan)).
- **Scheduler** decides what is due and queues jobs. **Job queue** runs them with concurrency limits. **Pipeline** runs
  each job's phases using the item's **adapter**.
- **Supervisor** starts, health-checks and restarts the helper servers, and reloads them after an item changes.
- **Ask orchestrator** runs the chat loop between the portal, Ollama and the tools.
- **Connectivity monitor** probes the internet and drives automatic sharing. **Gateway and Bonjour** serve the LAN.
- **Event bus** fans out progress and state changes to the admin API's event stream and the portal's status.

Go libraries embedded in `harbord`: `go-pmtiles` (extracts and dry runs), DuckDB (search index builds, with the
`httpfs` and `spatial` extensions linked in), SQLite with FTS5, R*Tree and `sqlite-vec`, `age` (the Phase 2 vault) and
minisign verification. Everything else is the Go standard library.

## Process model and supervision

`harbord` is registered with `SMAppService` from the app bundle as a LaunchDaemon (label
`io.github.atiannicelli.snug-harbor.daemon`). It runs as the dedicated service user `_harbor`, which has no shell and no
home folder, and is started by launchd at boot, before any login. launchd keeps it alive (`KeepAlive`).

`harbord` starts each helper as a child in its own process group, with a minimal environment and its working directory
on the stores. Helpers bind to `127.0.0.1` on fixed ports:

| Service | Port | Notes |
|---|---|---|
| Gateway (loopback) | 80 (8080 fallback) | Always on, so the portal works on the Mac itself |
| `kiwix-serve` | 8701 | `--library <state>/kiwix/library.xml --monitorLibrary --urlRootLocation /library --nodatealiases --blockexternal` |
| `ollama` | 8702 | `OLLAMA_HOST=127.0.0.1:8702`, `OLLAMA_MODELS` on the models dock, `OLLAMA_MAX_LOADED_MODELS=2` |
| Kolibri | 8703 | Phase 2 |
| Jellyfin | 8704 | Phase 2, base URL `/media`, served on the LAN at `/media` through the gateway |
| Open WebUI | 8705 | Phase 2, add-on |
| Immich server | 8706 | Phase 3. Served on the LAN at port `2283` through the gateway. Its Postgres, Valkey and machine learning stay inside their containers |

A non-default port keeps Snug Harbor's Ollama separate from any Ollama the user runs. `--nodatealiases` also serves each
book under its name without the date (`wikipedia_en_all_maxi`), so links, bookmarks and Ask citations keep working
after a resupply replaces the file. `--blockexternal` stops pages from linking out to the internet.

Each service has a health check: an HTTP probe every 30 seconds (kiwix-serve `/library/catalog/v2/root.xml`, Ollama
`/api/version`, Jellyfin `/media/health`). Its state moves through:

```mermaid
stateDiagram-v2
  [*] --> stopped
  stopped --> starting: start
  starting --> running: healthy
  starting --> failed: crash loop
  running --> unhealthy: probe fails
  unhealthy --> running: probe passes
  unhealthy --> starting: restart
  running --> stopping: stop
  stopping --> stopped
  failed --> starting: manual start
  stopped --> unavailable: runtime missing
  unavailable --> stopped: runtime stowed
```

- A crash or three failed probes in a row restart the service with exponential backoff (1 second doubling to 5 minutes).
- Five restarts within 10 minutes mark it `failed` and raise an alert. It then stays down until someone starts it from
  the menu bar.
- On start, `harbord` kills any orphaned children recorded in its pid files. On exit, it stops each process group.
- A service with nothing to serve (for example Kiwix with no ZIM files) stays `stopped`. One whose runtime isn't
  stowed is `unavailable`.

Logs go to `/Library/Logs/SnugHarbor/<service>.log`, rotated at 10 MB with five files kept.

**Jellyfin.** `harbord` runs Jellyfin as `_harbor`, like the other helpers, with its data and configuration in
`<state>/jellyfin`, its cache on the media drive and `ffmpeg` from its own runtime entry (the macOS build of Jellyfin
has none). It writes `network.xml` before each start: base URL `/media`, bound to `127.0.0.1:8704`, `127.0.0.1` as a
known proxy so Jellyfin takes client addresses from `X-Forwarded-For`, and no UPnP or auto-discovery. The first time
Jellyfin answers, `harbord` completes its setup through Jellyfin's own API:

- an admin account, whose generated password the app saves in the admin's Keychain (`harbord` keeps a copy in its
  database, because `_harbor` can't write to anyone's Keychain);
- a Movies, TV, Music and Audiobooks library, each on its own media folder;
- a passwordless **Household** account for TVs and shared devices, which can't change settings or delete anything
  (Jellyfin 12 asks every account for a password at sign-in, so people leave it empty);
- the server name **Snug Harbor**, the plugin repository and plugin auto-updates off, because Snug Harbor decides what changes
  on the server, and hardware transcoding with VideoToolbox on.

Setup runs again if a step fails or the media drive changes; it repoints the libraries at the folders on the new drive
and never moves files. Libraries the admin deletes in Jellyfin stay deleted. The **People** list in Settings › Media
creates Jellyfin accounts through the same API, and removing someone turns their account off rather than deleting it,
so their watch logbook is still there if they're added again. Each person can have accounts in more than one app:
when Immich is stowed, the same list creates an Immich account with the same password, whose login email is the
person's name in lower case at `harbor.local` (`sam@harbor.local`).

Jellyfin watches the media folders for new files, but only the folders of libraries it has already found something
in. So while a Snug Harbor library is empty, `harbord` checks its folder every 30 seconds, and once files have arrived
and stopped changing it asks Jellyfin to scan the libraries, once for each set of files. After that scan Jellyfin
watches the folder itself.

**Jellyfin upgrades.** Jellyfin rewrites its database when a new version first starts, so `harbord` never switches
versions with Jellyfin running on its data. Before activating another version it stops Jellyfin and copies its data
and configuration, with the server files of the version that ran on them, to `<state>/jellyfin-backups/<version>`.
Only the latest copy is kept. A new major version waits for the admin's approval in Settings › Media. **Roll back**
stops Jellyfin, restores the copy and runs the server files saved with it; every newer version then waits for approval.

**Immich (Phase 3).** Immich officially runs only in containers. `harbord` runs its official arm64 images (server,
machine learning, PostgreSQL with VectorChord, and Valkey) on Apple's `container` runtime, which runs each container in
a lightweight VM, without Docker.

- **The runtime.** The manifest pins a release of Apple's signed installer package. `harbor-helper` installs it only
  if its SHA-256 is one the helper itself knows and `pkgutil` reports Apple's Developer ID Installer certificate (team
  `UPBK2H6LZM`). The admin installs and updates it from Settings › Photos; an update stops Immich first, because the
  runtime can't be replaced while it runs.
- **The containers agent.** The runtime registers its services in the caller's per-user launchd domain and answers
  only callers there, so `harbord`, a system daemon, can't drive it directly. Instead it runs itself in `containers`
  mode as a LaunchAgent in the Background session of `user/<_harbor uid>`, which a role account has without anyone
  logging in. The agent owns the runtime: it starts it with Snug Harbor's own app root and the stowed guest kernel, loads
  the stowed images when any is missing, creates the network and the Postgres dock, runs the four containers in
  order and stops everything when asked. `harbord` sends it the stack it wants over a socket in `<state>/run/containers`
  and reads its status. Its watchdog pings Immich every 30 seconds and recreates the stack after three misses.
- **Memory limits.** Postgres 1 GB, Valkey 256 MB, machine learning 2 GB and the server 2.5 GB, with CPU limits to
  match. `harbord`'s memory check keeps about 6.3 GB free for Immich, so a large chat model and Immich don't both load
  on a 16 GB Mac.
- **Secrets.** Postgres and Valkey get random passwords, kept in `<state>/immich`. The Mac itself can reach them on
  the runtime's internal network, so the passwords are required.
- **Setup.** The first time Immich answers, `harbord` creates its admin account (the password goes to the admin's
  Keychain from Settings › Photos), points the map at the stowed Overture style when maps are stowed, and turns off
  version checks.
- **Upgrades.** Like Jellyfin's: before switching versions `harbord` dumps the database with `pg_dump`, stops the
  stack and copies the Postgres dock to `<state>/immich-backups/<version>`. A new major version waits for approval
  and **Roll back** restores the copy.
- **Before login.** If the runtime won't start while nobody is logged in, the agent reports `waiting_for_login` and
  keeps retrying, so Photos starts when the admin logs in. The seaworthy checklist then suggests automatic login (see
  [server-setup.md](server-setup.md#automatic-login-for-photos)), and the portal's Photos page says Photos starts when
  the admin logs in. The rest of Snug Harbor, Jellyfin included, still starts at boot.

## State and the stores layout

Snug Harbor keeps its own state on the internal disk:

```
/Library/Application Support/SnugHarbor/
  harbor.db          # SQLite: store entries, schedules, jobs, logbook, stow plans, alerts, settings, Ask sessions
  catalog/             # catalog.json, regions.json and their .minisig files (last good copy)
  kiwix/library.xml    # generated: every active ZIM on every dock
  maps/styles/         # generated MapLibre styles
  run/admin.sock       # admin API socket
  run/*.pid
/Library/Logs/SnugHarbor/
```

Content lives on one or more **stores docks**: the internal disk, external drives or both. Each dock holds a
self-describing `SnugHarbor/` folder (on the internal disk, `/Users/Shared/SnugHarbor`):

```
<Dock>/SnugHarbor/
  stores.json       # dock id, and per stores entry: item, variant, params, version, files, checksums, sizes, licences
  library/<store_id>/<version>/*.zim
  maps/<store_id>/<version>/<theme>.pmtiles
  search/<store_id>/<version>/search.sqlite
  models/              # OLLAMA_MODELS (one models dock per Mac)
  books/ files/ learn/ apps/ tools/
  runtimes/<store_id>/<version>/   # kiwix-serve, ollama, Jellyfin, ffmpeg, map fonts and sprites, Python and uv
  Media/Movies/ Media/TV/ Media/Music/ Media/Audiobooks/   # the household's media (on the media drive only)
  cache/jellyfin/      # Jellyfin's image and transcoding cache (on the media drive only)
  staging/<job_id>/    # in-flight downloads and builds
```

Jellyfin's and Immich's own state stays on the internal disk:

```
/Library/Application Support/SnugHarbor/
  jellyfin/{data,config,log}/
  jellyfin-backups/<version>/{data,config,server}/   # the copy taken before the last version change
  immich/              # Postgres and Valkey passwords, the machine-learning model cache
  immich-backups/<version>/   # pg_dump and the Postgres dock from before the last version change
  container/           # the container runtime's app root: unpacked images, the Postgres dock, the guest kernel
```

The photo library is `Media/Photos/` on the media drive, shared into the server and machine-learning containers. The
runtime's package, guest kernel and the saved images of all four containers are stowed under `runtimes/`, and Immich's
machine-learning models as their own entry, so Immich can be recreated with no internet.

- Every store entry has its own folder, and each version its own subfolder. Activating a version is a rename inside
  one dock, which is atomic, followed by an inventory update.
- `staging/` is on the same dock as the entry, so the rename never copies data. Staging is cleared of anything not
  owned by a running job at startup.
- Runtimes are stowed like content, so a Mac can be rebuilt with no internet from a stores drive.
- `stores.json` makes a dock portable. Plug a drive into another Snug Harbor Mac and *adopt* it: its entries join that
  Mac's store list without downloading again.
- Ollama keeps a single model store, so all models live on one dock (the internal SSD by default, because models load
  faster from it). Stow plan enforces this.
- If a dock disappears (a drive unplugged), its entries are marked `offline`, the services stop serving them, and
  nothing is deleted. They come back when the drive does.
- The **media drive** is the dock the Jellyfin entry is on. Its `Media/` folders hold the household's own files,
  which Snug Harbor never moves or deletes. They aren't stowed content, so they aren't in `stores.json`. Snug Harbor creates
  them owned by `_harbor` with an ACL that lets members of `admin` add, rename and delete files in Finder. Moving
  Jellyfin to another drive is an ordinary stow plan move; the admin moves the files themselves.

`harbor-helper` *adopts* a dock by creating `SnugHarbor/` owned by `_harbor`, turning off "Ignore ownership on this
dock" for external drives, and excluding `staging/` from Spotlight and Time Machine.

## The resupply pipeline

Every stow and resupply is a **job** for one store entry. A job moves through phases. Each phase is idempotent, so a
job interrupted by a power cut resumes where it left off.

```mermaid
flowchart TD
  DUE["Due or<br/>resupply now"] --> CHK["Check latest"]
  CHK --> NEW{"Newer?"}
  NEW -- "no" --> DONE["Record check"]
  NEW -- "yes" --> PF["Pre-flight"]
  PF --> FIT{"Fits?"}
  FIT -- "no" --> SKIP["Skip and alert"]
  FIT -- "yes" --> DL["Download<br/>to staging"]
  DL --> VER["Verify"]
  VER --> BLD["Build"]
  BLD --> ACT["Activate"]
  ACT --> HLT{"Healthy?"}
  HLT -- "yes" --> CLN["Delete old<br/>version"]
  HLT -- "no" --> RB["Roll back<br/>and alert"]
```

| Phase | What happens |
|---|---|
| `check` | The adapter asks the source for its latest version (OPDS entry, ETag, release tag, manifest digest, Overture release). If it matches the active version, the job ends `succeeded` with nothing to do. |
| `stow_plan` | The resolver measures the new version. The stow planner re-checks that the entry's dock can hold the new download and its work space next to the old version, plus the reserve. If not, the job ends `skipped` and raises an alert. |
| `download` | Files download to `staging/<job_id>/` with HTTP Range resumption, up to 5 retries with backoff, the optional bandwidth cap, and Metalink mirrors for Kiwix. Large items run one at a time. A GPL, LGPL or AGPL item whose source archive is at most 50 MB also downloads that archive into `source/`; if that fails, the job carries on and the portal links to the upstream copy. |
| `verify` | The publisher's checksum (Metalink, sidecar, index or pinned), the expected size and a format check: a ZIM opens and its checksum verifies, a PMTiles header reads, a SQLite file passes `PRAGMA integrity_check`, an archive lists cleanly. |
| `build` | Adapter-specific work: unpacking archives, building the search index with DuckDB, writing a Kolibri channel import. Most adapters skip it. |
| `activate` | Move the new version into place, update `stores.json` and the state DB, then reload the service (rewrite `library.xml`, regenerate map styles, swap the search database handle). |
| `health` | The service serves the new version: kiwix-serve lists the book and returns its main page, a tile reads from the new PMTiles, a test query returns rows, a model answers a one-token prompt. If not, the old version is reactivated and the job fails. |
| `cleanup` | Delete the old version and the staging folder, then record logbook. |

Jobs end in one of `succeeded`, `failed`, `cancelled` or `skipped`. While running they are `queued` or `running`. The
working copy stays live throughout, and a failed or cancelled job removes only its own staging folder.

**Ollama models** follow the same phases through Ollama's own API: `check` compares the registry manifest digest, `download`
is `POST /api/pull` (Ollama verifies each layer's digest), and `health` runs a one-token generation. Ollama only
swaps the tag when the pull completes, and it removes unused layers itself.

### Scheduling

- The scheduler wakes every minute. An entry is **due** when its next check time has passed and the current time is
  inside its window (if it has one). Each check is spread by up to 10% of its interval so entries don't all fire at
  once.
- Scheduled jobs run only while the connectivity monitor reports `online`. While offline they wait, and the store list
  shows "waiting for internet".
- After downtime, each overdue entry runs **once** (catch-up), not once per missed interval.
- **Resupply now** queues a job at the front of the queue, ignoring the window.
- Concurrency: one download over 1 GB at a time, plus up to three smaller ones; one build at a time. Users can pause
  the queue. Pausing finishes the current phase of running jobs and starts nothing new.

## Storage stow plan

Every change to the store list (adding, removing, changing a variant or region, moving to another dock) goes through
a **stow plan**. The stow planner computes the stow plan, the user reviews it, and only applying the stow plan changes anything.

```mermaid
flowchart LR
  CH["Changes"] --> RES["Size resolvers"]
  CAT["Manifest"] --> RES
  RES --> SZ["Sizes per item"]
  CUR["Current stores"] --> VOL["Per-dock totals"]
  SZ --> VOL
  FREE["Free space"] --> VOL
  VOL --> ST{"Status"}
  ST -- "green, amber" --> OK["Apply"]
  ST -- "red" --> SUG["Suggestions"]
  SUG --> CH
  ST -- "red" --> OVR["Override"]
  RAM["Memory"] --> AI["Model fit"]
  AI --> ST
```

For each item in the stow plan, the resolver (see [manifest.md](manifest.md#size-resolvers-and-stow plan)) returns the
download size `d`, labelled exact or estimate. The manifest's ratios turn it into:

- **stored** = `d × stored_ratio + overhead_bytes`
- **transient** = `d + d × work_ratio`, the space a resupply needs next to the live copy

For each dock, after the stow plan:

| Figure | Definition |
|---|---|
| `steady` | Sum of `stored` for every entry on the dock |
| `overhead` | Runtimes, generated files and indexes on the dock |
| `peak_extra` | The largest single `transient` on the dock, because large jobs run one at a time |
| `peak` | `steady + overhead + peak_extra` |
| `reserve` | `max(10% of capacity, 20 GB)`, configurable |
| `available` | Free space now, plus space Snug Harbor already uses on the dock |
| `headroom` | `available − (peak + reserve)` |

Status per dock is **red** if `headroom < 0`, **amber** if `headroom` is under 10% of `steady`, otherwise **green**.
The stow plan's status is its worst dock. The stow plan also reports:

- the totals per category and per item;
- the total **download** for this stow plan (only new or changed items);
- an **estimated time** from the measured download speed (a rolling average of recent downloads, or a short test
  download when there is no logbook);
- which sizes are estimates.

**Blocking and suggestions.** A red stow plan can't be applied without an override. The stow planner suggests changes that would
make it fit, each with the bytes it saves. Each suggestion is a ready-made change the app can add to the stow plan:

- the next smaller variant (comprehensive → standard → essential);
- a lower map zoom or fewer map themes (for example dropping buildings);
- a smaller region;
- a smaller model;
- moving an item to a dock with room.

**Override.** Applying a red stow plan, a stow plan with a model that may not run well on this Mac, or a stow plan with items whose
licence is still under review needs `override: true` and the stow plan's `acknowledgement.text`, echoed back exactly. The
server picks the text from the first reason that applies, so the app shows the right one:

| Reason | Text |
|---|---|
| Storage (red stow plan) | I understand this may fill the drive |
| Model too large for this Mac's memory | I understand this model may not run well on this Mac |
| Licence under review | I understand some items' licences are still under review |

**Staleness.** A stow plan is computed against a snapshot of free space and the store list. If either changes enough to
change the status (or any change to the store list happens), the stow plan becomes `stale` and must be recomputed before it
can be applied.

**Ongoing checks.** The same calculation runs inside every resupply job's `stow_plan` phase. If the new version
doesn't fit, the job is `skipped` with an alert, and the working copy stays. The dashboard shows used and planned space
per dock, and a 90-day trend from daily snapshots.

**Model fit.** For each model variant, the stow planner compares `ram_bytes` (weights × 1.2 plus the KV cache at the default
context length) with what the Mac can give the GPU: unified memory minus the larger of 4 GB and 25%, and no more than
macOS's GPU working-set limit (about two thirds to three quarters of memory). Up to 80% of that is **fits**, up to
100% is **tight**, and more is **too large**. Too-large models are blocked like a red dock, and the manifest
recommends the largest model that fits.

## Maps and offline search

```mermaid
flowchart LR
  STAC["Overture STAC"] --> REL["Latest release"]
  REL --> TILES["tiles.overturemaps.org"]
  TILES -- "range requests" --> EX["go-pmtiles<br/>extract"]
  EX --> RPM[("Region PMTiles")]
  EX --> OPM[("Overview PMTiles")]
  REL --> GPQ["GeoParquet on S3"]
  GPQ --> DUCK["DuckDB"]
  DUCK --> SQL[("search.sqlite")]
  ASSETS["Fonts, sprites"] --> STY["Style generator"]
  RPM & OPM --> STY
  STY --> ML["MapLibre in<br/>the browser"]
  SQL --> API["Places API"]
  API --> ML
```

**Tiles.** The `overture-pmtiles` adapter reads the newest release from `https://stac.overturemaps.org/catalog.json`,
then cuts tiles from `https://tiles.overturemaps.org/<release>/<theme>.pmtiles` with `go-pmtiles extract`. The global
archives are large (for 2026-11-18.0: base 192 GB, buildings 181 GB, transportation 135 GB, addresses 33 GB, places
20 GB, divisions 20 GB), but extracts read only the tiles they need through HTTP Range requests:

- **World overview** (`overture-overview`): base, transportation and divisions for the whole world up to zoom 6
  (about 1.8 GB) or zoom 8 (about 9.7 GB).
- **Region** (`overture-region`): the chosen themes inside the region's box or polygon at every zoom. Massachusetts is
  1.2 GB for land, roads, borders and places, 1.6 GB with buildings and 2.0 GB with addresses.

The size resolver is `go-pmtiles extract --dry-run`, so stow plan knows the exact bytes before downloading.

**Style.** `harbord` generates a MapLibre style for the stowed maps: the overview at low zooms, each region at
higher zooms, and one source per theme file. Fonts (glyph PBFs) and sprites come from the `runtime-map-assets` item, so
the style references nothing outside the Mac. When that item isn't stowed, the style leaves out `glyphs` and `sprite`
and the portal fills in: it renders labels with the Noto Sans fonts bundled in it, and draws the icons the style names
(`harbor-<group>` for each emergency group, such as `harbor-hospital`, and `harbor-pin`) whenever the sprite lacks
them. The portal fetches `/api/v1/maps/styles/{id}.json` and reads tiles with pmtiles.js directly from
`/maps/data/{store_id}/{theme}.pmtiles`, which the gateway serves with Range support.

**Search index.** The `overture-geoparquet` adapter builds an offline search database at stow time, while the Mac is
online:

1. Read the release's places, addresses and divisions GeoParquet files whose bounding boxes intersect the region,
   from Overture's public S3 bucket.
2. In DuckDB, keep the rows inside the region (and places at or above `min_confidence`). Flatten names, categories
   and address parts, and simplify division areas.
3. Write a SQLite database with plain tables, FTS5 tables for text search and R*Tree tables for spatial search.

| Table | Contents |
|---|---|
| `places`, `places_fts`, `places_rtree` | Name, category, emergency group, address, phone, website, confidence, point |
| `addresses`, `addresses_fts`, `addresses_rtree` | Number, street, unit, postcode, locality, region, country, point |
| `divisions`, `divisions_fts`, `divisions_rtree` | Name, subtype (country, region, county, locality), parent names, simplified area |
| `meta` | Overture release, region, build time, row counts |

Offline, `harbord` queries the database with plain SQLite. Nothing needs DuckDB, or the internet, after the build.
The places API supports:

- name and text search ranked by FTS5 relevance and distance;
- **nearest** by emergency group, using the R*Tree with an expanding box and exact distance;
- address search and reverse lookup (nearest address, plus the divisions containing the point, using point-in-polygon
  on the simplified areas).

Emergency groups are a small fixed set mapped from Overture's category taxonomy: `hospital`, `urgent_care`,
`pharmacy`, `doctor`, `shelter`, `police`, `fire_station`, `water`, `food`, `grocery`, `fuel`, `hardware`, `lodging`
and `community_centre`. The mapping ships with `harbord` and is applied at build time.

**Attribution.** The map always shows "© OpenStreetMap contributors" and "© Overture Maps Foundation" (and any other
credit a stowed map carries) in a line at its edge, as ODbL requires. Tapping it lists every stowed map's full
attribution and links to the Sources page, which has each theme's licence (ODbL for most themes, CDLA Permissive 2.0
for places, a per-source licence for addresses).

## AI and Ask

Ollama runs as a supervised child of `harbord`, bound to loopback, with its model store on the stores and the
Apple GPU (Metal) for inference. Its API is never exposed to the LAN. The portal talks only to `harbord`'s Ask API.

```mermaid
sequenceDiagram
  participant B as Browser
  participant R as harbord Ask
  participant O as Ollama
  participant T as Tools
  B->>R: POST message
  R->>O: chat with tools
  O-->>R: tool call
  R->>T: search_library, search_places
  T-->>R: results
  R-->>B: tool_result, citation
  R->>O: chat with results
  O-->>R: tokens
  R-->>B: token ... done
```

The orchestrator:

1. Adds a system prompt that tells the model to answer from the tools, cite sources and say when it doesn't know.
2. Calls Ollama's `/api/chat` with the tools below, then runs any tool calls and feeds back the results. It stops after
   six rounds.
3. Streams everything to the browser as server-sent events (`queued`, `start`, `token`, `thinking`, `tool_call`,
   `tool_result`, `citation`, `done`, `error`). A browser that loses the stream can re-attach with `Last-Event-ID`.

| Tool | What it does |
|---|---|
| `search_library(query, limit)` | kiwix-serve full-text search across every stowed book. Returns titles, snippets and local URLs |
| `read_article(url)` | Fetches a local article from kiwix-serve, strips it to text, and trims it to fit the context |
| `search_places(query, near, group, radius_m)` | Name or nearest search on the offline places index |
| `search_my_docs(query)` | Semantic search over uploaded documents (`nomic-embed-text` embeddings in `sqlite-vec`) |

Every source the answer used becomes a numbered `citation` that links to the local page, map point or document, so
people can check the answer.

**Models.** The admin picks the chat model (default: the largest stowed model that has the `tools` capability and fits
memory) and the embedding model. Models without tool support (for example Gemma 3) are offered only for vision. The
admin API accepts and stores a `vision_model`, but nothing uses it yet.
Ollama keeps a model loaded for 30 minutes after its last use. Snug Harbor requests are queued, one generation at a time per
model. When eight are waiting, new requests get `503` with `Retry-After`.

**Not medical advice.** Small local models make things up, including medicine doses. The first time a browser opens
Ask, the portal shows a notice that answers are not medical advice, can be wrong (including doses and dosages) and
should be checked against the stowed references and, when possible, a professional. A short version stays under the
question box at all times.

**Sessions.** LAN users don't have accounts. The gateway gives each browser a random `harbor_client` cookie, and Ask
sessions belong to that cookie. A browser lists only its own sessions. Sessions are deleted after 30 days without use.

**Documents.** There are two kinds:

- **Library documents** are uploaded by the admin through the menu-bar app. Everyone's `search_my_docs` can search
  them.
- **Session documents** are attached to one chat from the portal and searched only in that chat. LAN uploads are off by
  default (`allow_uploads: false`). When on, they are limited to 25 MB per file and 5 files per session.

`harbord` reads PDF, HTML, Markdown and plain text itself and converts DOCX and RTF with macOS `/usr/bin/textutil`
(DOCX falls back to reading the document XML directly). An embedding model must be stowed first; without one, uploads
get `409 embedding_model_missing`. The text is split into chunks of about
800 tokens, embedded, and stored in `<primary dock>/SnugHarbor/files/documents/` with its vectors in `documents.sqlite`.
The same database has an FTS5 table, so the portal's unified search can also find library documents by keyword.

**Open WebUI** (Phase 2) is an optional add-on for people who want its interface. It runs behind the gateway on its own
port and talks to the same Ollama.

## Networking and LAN sharing

```mermaid
flowchart LR
  DEV["Phones and laptops"] --> RT["Home router"]
  RT --> LST["LAN listener<br/>sharing on"]
  MAC["Browser on the Mac"] --> LO["Loopback listener"]
  LST & LO --> GW["Gateway router"]
  GW --> PORT["Portal and API"]
  GW --> KX["/library"]
  GW --> MP["/maps/data"]
  GW --> FL["/files"]
  GW --> P2["/media, /learn<br/>Phase 2"]
  CON["Connectivity<br/>monitor"] -- "share mode" --> LST
  BJ["Bonjour<br/>harbor.local"] -.-> DEV
```

**Gateway.** The gateway is an HTTP reverse proxy inside `harbord`.

- It always listens on `127.0.0.1`, so the portal works on the Mac itself.
- Turning on sharing adds a listener on all interfaces; turning it off closes that listener and its open connections.
- It uses port 80. If the daemon can't bind it, it falls back to 8080, and the app shows the address it actually uses.
  Changing the port to one that can't be bound, when 8080 can't be bound either, returns `422` with the pointer `/port`.
  If the listener or Bonjour fails when sharing is turned on, `PUT /lan/sharing` returns `500 internal`.
- It answers only to IP addresses, single-label names, `localhost` and names under LAN-only domains (`.local`, `.lan`,
  `.home.arpa`, `.internal` and similar). Any other `Host` gets `421 Misdirected Request`, so a public web page can't
  reach it through DNS rebinding.

Routes:

| Path | Goes to |
|---|---|
| `/`, `/assets/*` | The embedded portal |
| `/api/v1/*` | The portal API |
| `/library/*` | `kiwix-serve` (which runs with `--urlRootLocation /library`) |
| `/maps/data/{store_id}/{file}.pmtiles` | Map tiles from the stores, with Range support |
| `/maps/assets/*` | Fonts and sprites |
| `/files/*` | Stowed files such as OpenStax PDFs, firmware and installers |
| `/files/{store_id}/source/*` | Source code stowed with a GPL, LGPL or AGPL item of any kind, such as `kiwix-serve` (see [Source code for copyleft items](manifest.md#source-code-for-copyleft-items)) |
| `/media/*` | Jellyfin, an app route (Phase 2) |
| `/learn/*`, `/tools/*` | Kolibri and static tools (Phase 2) |

The portal is a single-page app with hash routes (`/#/library`, `/#/maps`, `/#/ask`), so its pages never collide with
proxied paths. The Mac app and Ask citations link straight to portal views with these routes; they are listed under
[Portal deep links](../api/README.md#portal-deep-links). Services that can't run under a path prefix get their own
proxied port.

The LAN side is read-only. The gateway allows only `GET`, `HEAD` and `OPTIONS`, apart from the portal API's Ask and
upload endpoints and app routes. The admin API is never reachable over TCP.

**App routes.** An app route passes a path prefix to a web app with its own accounts on loopback, which runs with the
prefix as its base URL. Jellyfin at `/media` is the first. Under an app route:

- LAN clients may use any method, including `POST`, `PUT` and `DELETE`, and WebSocket upgrades reach the app, which
  Jellyfin's apps use for remote control and playback sync.
- The same-origin rule doesn't apply, because the apps' native clients send no `Origin` and the app authenticates
  every request itself. `OPTIONS` goes to the app. The `harbor_client` cookie isn't set or passed on.
- Request bodies are limited per app (64 MiB for `/media`).
- The gateway sets `X-Forwarded-For` and passes the `Host` the client used. The LAN gate, the `Host` check and the
  framing headers apply as everywhere else. Responses stream without buffering.
- While the app is down, pages get a short "isn't available right now" page that retries every 30 seconds, and API
  calls get `503 section_unavailable`.

The gateway stays the only listener on the network. Immich (Phase 3) can't run under a path prefix, so the gateway
passes LAN port `2283` to Immich on `127.0.0.1:8706` as a *port app*: the app-route rules above apply to the whole
port, with no upload size limit, because phone backup uploads whole videos. The map style and `.pmtiles` routes send
CORS headers, so Immich's web app on port `2283` can load the stowed map from the portal's port.

**Names.** `harbord` registers the HTTP service as `_http._tcp` with the system's mDNSResponder (`DNSServiceRegister`).
It also registers address records for `harbor.local` on each LAN interface (`DNSServiceRegisterRecord`). If another
device already uses the name, it tries `harbor-2.local` up to `harbor-9.local` and shows the one it got. The portal
and the menu bar show the IP address and a QR code for devices that can't resolve `.local` names (some Android
versions).

**Plain HTTP.** The gateway serves plain `http://`, because there is no certificate a LAN device would trust for
`harbor.local` or a bare IP address. Browsers share location only with pages served over HTTPS (or from `localhost`),
so phones and laptops on the LAN won't share theirs with the portal. The map's **Find me** button therefore falls back
to long-pressing the map to mark where you are, and nearest-place searches start from that point.

**Connectivity monitor.** Every 60 seconds it checks:

- that the Mac has a LAN address and can reach its router;
- the internet, with HTTP probes to independent endpoints (`captive.apple.com/hotspot-detect.html`,
  `connectivitycheck.gstatic.com/generate_204`, `1.1.1.1/cdn-cgi/trace`) and a DNS lookup.

It reports one of:

| State | Meaning |
|---|---|
| `online` | At least two probes pass |
| `degraded` | Only one probe passes |
| `captive` | A probe is redirected to a login page |
| `offline` | No probe passes but the router answers |
| `no_network` | The Mac has no LAN connection at all |

**Sharing modes.** The `share_mode` setting (**Share on the network** in the app) decides when sharing turns on by
itself:

| Mode | What happens |
|---|---|
| `home` (the default) | Sharing is on whenever the Mac is on a network the user marked as home |
| `outage` | On a home network, sharing turns on when the state has been `offline` for `offline_minutes` (default 5), and raises an alert. When the internet comes back, sharing stays on unless `auto_disable` is set |
| `off` | Sharing turns on only by hand |

- Automatic sharing never starts on a network that isn't marked as home, so a laptop at a café or on a work network
  doesn't open its library to strangers, and never from `no_network`, because there's nobody to share with.
- Turning sharing on by hand works on any network and in every mode.
- In `home` mode, turning sharing off by hand holds it off until it's turned on again, the Mac joins another network or
  the mode changes.
- Switching to `off`, or unmarking the home network, turns off sharing that turned on by itself. Sharing turned on by
  hand stays on.
- Settings saved before the modes existed migrate: `auto_enable` on becomes `home`, off becomes `off`.

**Home networks.** The app marks or unmarks the current network with `PUT /lan/network/home`, and onboarding offers it
as a checklist item. `GET /lan` reports the current network and whether it's home. harbord identifies a network by
its default router's MAC address and the subnet: it reads the default route and the router's ARP entry from the
routing table (a `sysctl`, with no subprocess) and stores a hash of the two. The Wi-Fi network name would be friendlier,
but macOS only reveals it to processes with Location permission, which a root LaunchDaemon can't ask for; the router's
MAC address needs no permission, also works on Ethernet, and a different router on the same subnet still counts as a
different network. If the router's ARP entry has expired but the interface, router address and subnet are unchanged,
harbord keeps the last identification. When it can't identify the network at all, sharing doesn't turn on by itself
and marking returns `409 network_unknown`. Sharing that turned on by itself turns off again when the Mac moves to a
different network.

## Unattended recovery

The Mac must come back on its own after a power cut, with no one there to log in. The onboarding wizard's
**server-seaworthy checklist** checks and, where the user agrees, applies these settings through `harbor-helper`. The
full procedure is in [server-setup.md](server-setup.md).

| Setting | Why |
|---|---|
| FileVault off | With FileVault on, the Mac waits at the unlock screen after a restart and nothing runs |
| `pmset autorestart 1` | Power back on after a power failure |
| `pmset sleep 0`, `disksleep 0` | Keep serving and keep schedules on time |
| `AutomountDisksWithoutUserLogin` | External stores drives mount before anyone logs in |
| UPS for the Mac and the router | Ride through short cuts and shut down cleanly on long ones |
| Fixed address (manual IP or a DHCP reservation) | The IP address in QR codes and bookmarks stays the same |
| Firewall allowance for `harbord` | Lets the LAN reach the gateway with the application firewall on |

`harbord` and `ollama` run before login, so a restart needs no human. On boot, `harbord` waits up to five minutes for
the docks in its store list to appear, then starts whatever is available and marks the rest `offline`. Interrupted
jobs resume from their last completed phase.

Turning FileVault off means anyone with the Mac in their hands can read the disk. That is acceptable for public
content. Personal documents belong in the Phase 2 vault, which has its own encryption.

## Security and privacy

**Threat model.** People on the LAN are trusted to read, not to change anything. The Mac's admin user is trusted
completely. The internet is untrusted: everything downloaded is verified, and the manifest is signed.

- **No telemetry**, no accounts and no remote access. Snug Harbor connects only to the manifest, the publishers in your store
  list and the connectivity probes.
- **Manifest signing.** `catalog.json` and `regions.json` are signed with minisign (Ed25519) in CI. `harbord` refuses
  a manifest that doesn't verify or that is older than the one it has.
- **Download verification.** Publisher checksums where they exist, then size and format checks for everything. Runtimes
  are pinned to a SHA-256 in the manifest.
- **Least privilege.** `harbord` runs as `_harbor`, which owns only the Snug Harbor folders. `harbor-helper` runs as
  root only for the setup actions listed above, only when the app asks over XPC, and checks the app's code signature.
- **Admin socket.** `/Library/Application Support/SnugHarbor/run/admin.sock` is owned by `_harbor` with group `admin`
  and mode `0660`. `_harbor` isn't a member of `admin`, so `harbor-helper` gives the `run/` folder (mode `0750`) the
  `admin` group and the socket inherits it. If the folder has another group, `harbord` logs a warning and makes the
  socket `0666`. Either way `harbord` checks the caller's credentials (`LOCAL_PEERCRED`) and accepts only root, its
  own user and members of `admin`.
- **LAN hardening.** The LAN side is read-only. Every helper listens on loopback. Upload size limits and per-client
  rate limits apply to Ask (20 new sessions and 10 messages a minute). The `harbor_client` cookie is `HttpOnly` and
  `SameSite=Strict`. `POST`, `PATCH` and `DELETE` requests need an `Origin` whose host matches the `Host` (or
  `Sec-Fetch-Site: same-origin`); anything else gets `403 cross_origin`. The portal sends this Content Security
  Policy, so a page can't load anything from the internet:

  ```text
  default-src 'self'; img-src 'self' data: blob:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'
  ```

  `blob:` workers and images are what MapLibre and pmtiles.js need. Responses also carry `X-Frame-Options: DENY`,
  except `/library/content/*`, which sends neither header: the portal's reader shows kiwix-serve pages in a
  same-origin iframe. Those pages come from ZIM files, and kiwix-serve's `--blockexternal` stops them linking out.
  Stowed HTML, SVG and XML files under `/files/*`, and its directory listings, get a `sandbox` policy instead
  (`sandbox; default-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; media-src 'self';
  frame-ancestors 'none'`), so they can't run scripts on the portal's origin. Documents (`DocumentFile`) are served
  `inline`.
- **Vault (Phase 2).** Files are encrypted with `age` to a public key kept on the Mac, so scheduled syncs can encrypt
  without being able to decrypt. The private key is itself encrypted with a passphrase. Unlocking needs the passphrase
  on the Mac, and LAN access to the vault is off by default.
- **Updates.** Sparkle updates are signed with EdDSA, and the app, daemon and helper are signed with a Developer ID,
  notarized and built with the hardened runtime.

## The offline guarantee

After a successful stow, nothing Snug Harbor serves needs the internet:

- Every helper binary, model, font, sprite, style and script is on the Mac.
- The portal is embedded in `harbord` and its Content Security Policy blocks remote loads.
- Search, places and Ask run against local indexes.
- The DuckDB build runs only at stow time; offline queries use plain SQLite.

The **seaworthy check** proves it. It comes in three levels, each run from the menu bar or the admin API:

| Level | What it checks |
|---|---|
| `quick` | Every service is `running` and answers its health probe; every active store entry's files exist with the recorded sizes |
| `full` | Everything in `quick`, plus: every portal page and API endpoint answers through the gateway; every ZIM opens and serves its main page; every map loads a tile at three zooms; a place search and an Ask round trip work; the portal's HTML, CSS and JavaScript reference no remote URL |
| `offline_drill` | A guided "unplug the router" drill. The app asks you to disconnect the internet, waits for the monitor to report `offline`, confirms that sharing is on (on a home network, unless **Share on the network** is **Off**), runs `full`, then asks you to reconnect |

The result is a list of checks with pass, warn or fail. Each warning or failure comes with help for solving it:

- **`message`** is what the check found, in technical terms. The Mac app shows it as detail.
- **`impact`** is what stops working until it's fixed, in plain words.
- **`steps`** are the things to do, in order. The first is also `fix`, so older clients still show something.
- **`fix_action`** is a setting `harbor-helper` can apply, which the app offers as **Fix it**.
- **`fix_screen`** is the app screen where the steps are done, which the app offers as an **Open** button. A check's
  `subject` is the fallback.

The advice lives in one table, `harbord/internal/seaworthy/guide.go`, and is attached to each check as it joins a run,
so the probes only describe what they found.

The portal's `GET /status` lists up to five of the failing and warning checks, with only their title and `impact`. A
check's message and steps can name files and carry error text, and the portal is open to the whole network, so they
stay in the Mac app.

## Updates and distribution

- Snug Harbor ships as a signed and notarized DMG, and as a Homebrew cask (`brew install --cask resupply`).
- The daemon and helper live inside the app bundle (`Contents/MacOS/harbord`, `Contents/Library/LaunchDaemons/*.plist`)
  and are registered with `SMAppService`, so updating the app updates them. Sparkle handles updates for DMG installs.
  The cask sets `auto_updates true` so Homebrew defers to Sparkle.
- After an update, the app asks `harbord` to restart. Jobs pause at a phase boundary and resume.
- The manifest updates independently of the app, daily, from GitHub Pages.

## Risks to validate in the MVP spike

| Risk | Stow plan |
|---|---|
| Metal access for `ollama` started by a pre-login LaunchDaemon | Test on macOS 26. Fallback: run `ollama` as a LaunchAgent for a dedicated auto-login account, which FileVault-off already allows |
| Binding port 80 as `_harbor` | macOS lets unprivileged processes bind low ports on all interfaces; confirm for the loopback and wildcard listeners. Fallbacks: launchd socket activation, or port 8080 |
| Overview map size by zoom | Dry runs measured 1.8 GB (z6) and 9.7 GB (z8). Confirm the styling at the overview-to-region handover |
| Search index size | Estimated at 2.1 GB for Massachusetts with addresses. Measure the real database |
| `harbor.local` with mDNSResponder | Confirm `DNSServiceRegisterRecord` from a daemon, and name conflicts |
| Apple `container` starting before login | Proven with a role account on a Mac already booted; the cold-boot test on the server Mac is in [spikes.md](../harbord/docs/spikes.md#4-immich-on-apple-container-before-login). Fallback: Photos waits for the admin's login, and the checklist suggests automatic login |
| Licences under review | See [manifest.md](manifest.md#licences-and-attribution) |
