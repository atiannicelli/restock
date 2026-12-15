# Snug Harbor naming and migration contract

This document locks the names and migration rules for the Restock -> **Snug Harbor** rename. It is the contract for the migration issues/PRs (issue #17 / Option A, all-the-way rename).

## Product and identity

| Area | Current | New (end state) |
|---|---|---|
| Product name | Restock | **Snug Harbor** |
| Network host | `restock.local` | **`harbor.local`** |
| Repo / slug | `restock` / `atiannicelli/restock` | `snug-harbor` / `atiannicelli/snug-harbor` |
| Go module / daemon dir | `github.com/atiannicelli/restock/restockd` | `github.com/atiannicelli/snug-harbor/harbord` |
| Daemon binary | `restockd` | `harbord` |
| Helper binary | `restock-helper` | `harbor-helper` |
| Mock / snapshots | `restock-mock`, `restock-snapshots` | `harbor-mock`, `harbor-snapshots` |
| Swift package | `Restock` | `SnugHarbor` |
| Swift modules/targets | `Restock*` / `restock-*` | `Harbor*` / `SnugHarbor*` (consistent `Harbor` prefix for app modules: e.g. `HarborApp`, `HarborKit`, `HarborAPI`, `HarborUI`, `HarborMock`, `HarborHTTP`, `HarborHelperCore/Shared`) |
| Bundle IDs / LaunchDaemon labels | `io.github.atiannicelli.restock` (+ `.daemon`, `.helper`) | `io.github.atiannicelli.snug-harbor` (+ `.daemon`, `.helper`) |
| Mach service / helper identifiers | `io.github.atiannicelli.restock.helper` | `io.github.atiannicelli.snug-harbor.helper` |
| Service user / group | `_restock` | `_harbor` |
| State dir | `/Library/Application Support/Restock` | `/Library/Application Support/SnugHarbor` |
| Logs dir | `/Library/Logs/Restock` | `/Library/Logs/SnugHarbor` |
| Admin socket | `.../Restock/run/admin.sock` | `.../SnugHarbor/run/admin.sock` (keep `admin.sock` filename) |
| State DB | `restockd.db` | `harbor.db` |
| Volume data root | `<mount>/Restock/` | `<mount>/SnugHarbor/` |
| Internal shared root | `/Users/Shared/Restock/` | `/Users/Shared/SnugHarbor/` |
| Catalog key file | `catalog/restock-catalog.pub` | `catalog/snug-harbor-catalog.pub` (**same key value**, renamed only) |
| Catalog / Pages base URL | `https://atiannicelli.github.io/restock/catalog/v1/` | `https://atiannicelli.github.io/snug-harbor/catalog/v1/` |
| Sparkle feed / appcast | `.../restock/appcast.xml` | `.../snug-harbor/appcast.xml` |

## Domain glossary (Option A, all the way)

The rename is semantic, not cosmetic: user-facing copy, code identifiers, OpenAPI/JSON fields, DB schema/keys, routes, and on-disk manifest fields all move to Option A.

| Concept | Current | New (UI) | New (code/model) | Notes |
|---|---|---|---|---|
| Whole collection | stockpile | **Stores** / "your stores" | `Stores` / `storesRoot` | The content kept in the harbor. |
| Stocked item / stock entry | stock / stock entry | **Store item** | `StoreEntry` (was `StockEntry`) | One stowed thing. |
| Add/download action | stock | **Stow** | `stow` / job kind `stow` | "Stow this item." |
| Update action | restock | **Resupply** | `resupply` / job kind `resupply` | Scheduled or manual update. |
| Catalog | catalog | **Manifest** | `Manifest` (internal/package naming may keep `catalog` only where required by migration; prefer `manifest`) | List of available supplies. |
| Catalog item | catalog item | **Supply** / manifest item | `SupplyItem` / `ManifestItem` (pick one consistently; prefer `ManifestItem`) | A thing available to stow. |
| Starter kit | kit | **Loadout** | `Loadout` | Sized starter selection. |
| Pre-flight / plan | pre-flight / plan | **Stow plan** | `StowPlan` / `Plan` | "Know before you stow." |
| Volume / drive | volume / drive | **Dock** | `Dock` | Storage location. |
| Custom item | custom item | **Custom cargo** | `CustomCargo` | User-added source. |
| Retired item | retired item | **Retired item** | `RetiredItem` | Kept served/readable but no longer resupplied; "retired" stays (user preference). |
| Activity / history | activity / history | **Logbook** | `Logbook` / `LogbookEntry` | Past jobs/events. |
| Readiness | readiness | **Seaworthy check** (UI copy) | `Readiness`/`Seaworthy` renamed consistently in code per implementation PR | Meaning stays explicit. |

Field/kind rename examples (apply everywhere, including migrations): `last_restocked_at` -> `last_resupplied_at`, `next_restock_at` -> `next_resupply_at`, `restock_used_bytes` -> `resupply_used_bytes` (confirm semantic name in implementation), job/history kind `restock` -> `resupply`, stock-related IDs/routes/kinds -> store/stow equivalents, "Stock" view -> "Stores".

Safety-critical copy remains explicit even when themed (e.g. **Share on the network**, **Only during an outage**, permission/Full Disk Access wording stays clear).

## Compatibility and migration contract

These are invariants. Migration PRs must not violate them.

1. **No redownload / no media byte copy.** Existing downloaded content and media remain in place on the same disk. The migration must not require re-downloading stocked content and must not copy media/photo/movie bytes.
2. **In-place migration, data preserved.** A live Restock install (state + volume data) upgrades in place to Snug Harbor. State/config, schedules, history, settings, Ask sessions, Jellyfin/Immich state, and on-disk stores/media/photos are preserved.
3. **Reinstall is allowed only as migration.** A fresh app/daemon binary install is fine only when it auto-detects and adopts old Restock state + volume data. A clean wipe/reinstall that loses data or forces redownload is not acceptable.
4. **Volume root migration.** `<mount>/Restock/` is migrated/renamed to `<mount>/SnugHarbor/` (atomic same-filesystem rename). `/Users/Shared/Restock/` migrates to `/Users/Shared/SnugHarbor/`. Old roots are recognized for adoption/migration; content bytes are not moved between disks.
5. **Identity migration.** `_restock`/old LaunchDaemons/paths are migrated to `_harbor`/new LaunchDaemons/paths. Existing files are re-owned to `_harbor` as needed.
6. **Signing key value stays the same.** The minisign catalog signing key value is unchanged; only the key filename/constant/embed name changes. This is not a key rotation.
7. **Compatibility mirrors during cutover.** Temporarily mirror old GitHub Pages/catalog/appcast URLs (`/restock/...`) to new (`/snug-harbor/...`) for existing installs.
8. **Idempotent and recoverable.** Migrators must be safe to re-run and leave a migration marker/version plus a read-only backup of old state for rollback/debug.

## Mini rollout constraints (known live install)

The current mini is a real server (Mac mini, admin socket at `/Library/Application Support/Restock/run/admin.sock`, app build on Restock, Disko adopted with Jellyfin media at `/Volumes/Disko/Restock/Media/Movies`, Immich photos/library configured). Rollout must:

- back up `/Library/Application Support/Restock/` (especially `restockd.db`) and volume manifests before migration;
- keep existing Jellyfin media (61 movies on Disko) and Immich photos/accounts intact;
- not trigger content re-downloads;
- verify `_harbor` daemon/helper, `http://harbor.local`, Stores/Logbook, Jellyfin, and Immich after migration.

For the procedure on the mini, see [migration-runbook.md](migration-runbook.md).

## Migration issue sequence

1. #17 Naming glossary + compatibility contract (this document)
2. In-place state/service migrator (Restock -> Snug Harbor)
3. Volume data root migrator (`Restock/` -> `SnugHarbor/`), no redownload
4. Mechanical identity/bundle/module/path/host rename
5. Domain rename (Option A, all the way), with DB/JSON/API migrations
6. Verification: build/tests + no-redownload migration matrix
7. Cutover/rollout: repo/pages/appcast/Homebrew mirror + in-place mini upgrade

All migration PRs should reference #17 and state how they satisfy the no-redownload/no-data-loss invariant.

## Decisions made while implementing #21

These refine the tables above. Where they differ, this section wins.

- **Wire names.** Routes, JSON keys, enum values and event types use the snake_case form of each term: `/stores`,
  `store_id`, `supply_id`, `dock_id`, `stow_plan_id`, `loadout_id`, `manifest_version`, `last_resupplied_at`,
  job kinds `stow` and `resupply`, entry state `stowing`, phase `stow_plan`, events `stores.updated`, `stow_plan.stale`
  and `seaworthy.updated`.
- **The manifest routes** are `/manifest`, `/manifest/sync`, `/manifest/categories`, `/manifest/supplies`,
  `/manifest/loadouts` and `/manifest/custom-cargo` (they were `/catalog/…`, `/catalog/items` and `/catalog/custom-items`).
- **`restock_used_bytes` became `stores_used_bytes`**, not `resupply_used_bytes`: it is the space the stores use on a
  dock, which has nothing to do with resupplying.
- **Stored ids and content paths are unchanged.** `stk_` ids, `pln_`, `job_`, `alr_`, `doc_` and `rdy_` prefixes and
  the `library/stk_<id>/<version>/` folders stay, so no content moves and Jellyfin and Immich keep their paths.
- **The published catalog format is unchanged.** `catalog.json`, `regions.json`, their `.minisig` files, the `items`
  and `kits` keys, the `catalog/` source folder, the `.../catalog/v1/` URL, the `$defs` names in `catalog/schema.json`
  and the `harbord catalog` subcommand keep their names. Code, the API and the UI call the same thing the manifest,
  its supplies and its loadouts. `docs/catalog.md` documents the format and keeps its wording.
- **The per-dock file is the inventory.** `stockpile.json` is now `stores.json`, and the Go type is `Inventory`, which
  frees the name Manifest. The migrator rewrites it and keeps `stockpile.json.pre-snugharbor`.
- **Left alone on purpose:** Apple container volumes and the on-disk `volumes/` folder the runtime owns, Immich's
  Postgres volume backup record, Overture's STAC catalog, macOS `/Volumes` and `/System/Volumes`, the Ask package's
  chat `history`, `window.history`, and library-document text such as "emergency plan".
- **Immich and Jellyfin account emails** moved to `@harbor.local` (#28). Existing accounts keep working because they
  are tracked by id.

## What the state migrator renames (#21)

`harbord migrate` rewrites, in `harbor.db`: the `docs.kind` values (`stock` to `stores`, `plan` to `stow_plan`,
`history` to `logbook`, `volume` to `dock`, `custom_item` to `custom_cargo`, `readiness` to `seaworthy`); the JSON keys
in every document and setting (`stock_id`, `item_id`, `volume_id`, `plan_id`, `kit_id`, `last_restocked_at`,
`catalog_version`, the `catalog` settings block and the rest of `jsonKeys` in `internal/migrate/domain.go`); the enum
values in the fields they belong to (`state`, `kind`, `trigger`, `phase`, `source`, `added_by`, alert and problem
`code`); and the KV key `catalog_sync` (now `manifest_sync`). Free text is never touched. Each dock's `stockpile.json`
becomes `stores.json` the same way. It is safe to run twice.
