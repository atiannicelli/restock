# Migrating a Restock install to Snug Harbor

This is the one-time, in-place migration for an existing Restock Mac (the mini). It keeps all stowed content where it
is: nothing is downloaded again and no content bytes are copied. The contract is in
[naming-migration.md](naming-migration.md); this is the procedure.

## What the migrator does, and does not do

`harbord migrate` (run as root):

- stops and disables the old Restock launchd jobs;
- takes a small backup next to the new state folder: `…/SnugHarbor.pre-migration-<time>/` holds the database (with its
  WAL files), the settings files, and Jellyfin's config and databases. It skips the big trees (Immich data, models,
  caches);
- **renames** the state folder `/Library/Application Support/Restock` to `…/SnugHarbor` and the log folder to
  `/Library/Logs/SnugHarbor`, and leaves a symlink at the old state path (see risks);
- renames `restockd.db` to `harbor.db` and rewrites it: document kinds, JSON keys, enum values and paths;
- renames each dock's `Restock/` folder to `SnugHarbor/` (and `/Users/Shared/Restock`), checking that the file and byte
  counts and the directory itself are unchanged, and turns `stockpile.json` into `stores.json`;
- rewrites Jellyfin's library paths in its config files and databases, so movies keep their ids and watch history;
- creates the `_harbor` user and group with `_restock`'s numbers, so files already have the right owner, then writes a
  marker (`migration-from-restock.json`).

It does **not** register the new launchd services: open Snug Harbor.app once and approve its background items.

It is safe to run twice. It refuses to merge if both old and new folders exist.

## Before

1. Build the new app on a Mac that is not the mini (`make`, or take the DMG from CI) and copy it over. Do not delete
   Restock.app yet.
2. **Back up.** The migrator's backup is small and covers only what it edits. For everything else use Time Machine or a
   copy of `/Library/Application Support/Restock` (it includes Immich's database volume). Content on the drives
   (`/Volumes/Disko/Restock`) is renamed, not rewritten, but back up anything you cannot re-create.
3. Note the numbers to compare afterwards: Jellyfin's item count (61 movies on Disko), Immich's photo count, and the
   job list (`harbord` admin API `GET /jobs`).
4. Quit Restock.app.

## Rehearse

Dry runs change nothing and print every step:

```sh
sudo /Applications/SnugHarbor.app/Contents/MacOS/harbord migrate --dry-run --volume-root /Volumes/Disko
```

Read the report: the docks to rename, the file and byte counts, the Jellyfin files it will rewrite. A warning or an
error here is a reason to stop.

## Migrate

```sh
sudo /Applications/SnugHarbor.app/Contents/MacOS/harbord migrate --volume-root /Volumes/Disko
```

Pass `--volume-root` for each external dock that is not mounted under `/Volumes` or that you want named explicitly (every
volume under `/Volumes` is checked anyway). Then open Snug Harbor.app, let it register the background items, and approve
them in System Settings › General › Login Items & Extensions.

## Verify

- `http://harbor.local` serves the portal. `restock.local` no longer answers.
- Stores shows every item it showed before, all `ready`, with the same versions and sizes.
- **Jobs and the Logbook:** no stow or resupply job was queued, and the Logbook still has the old entries.
- No download started: no item shows `stowing` or `resupplying`, and the queue is empty.
- Jellyfin shows the same number of movies, and a movie you watched is still marked watched.
- Immich is running and shows the same number of photos, and Alex and Kathleen can still sign in.
- `ls /Volumes/Disko/SnugHarbor` shows `stores.json`, `library/`, `Media/`; `stockpile.json.pre-snugharbor` is the
  backup of the old inventory.
- `ls -ld /Library/Application\ Support/SnugHarbor` is owned by `_harbor`.
- `launchctl print system/io.github.atiannicelli.snug-harbor.daemon` is running as `_harbor`.

## Known risks

- **Immich's container runtime.** Apple's container runtime keeps metadata under the state folder. If any of it holds
  absolute paths into the old folder, the symlink at the old path keeps them working. If Immich does not start, do
  not delete anything: the Postgres volume is in `SnugHarbor/container/volumes/`, and Immich's own backups are in
  `SnugHarbor/immich-backups/`.
- **Jellyfin ids.** Jellyfin derives item ids from paths. The migrator rewrites its databases so ids survive; check that
  watch history is intact before removing the backup.
- **Accounts created before the rename** keep their `@restock.local` emails and keep working. A person removed before
  the rename and added again gets a new account.
- **The catalog URL saved in settings** still points at the old GitHub Pages path until the rollout step (#23) mirrors
  it.

## Roll back

Nothing outside the renamed folders changed, and the old data is still there under its new names.

1. Quit Snug Harbor.app and stop its jobs.
2. Remove the symlink at the old state path, then move the folders back: `…/SnugHarbor` → `…/Restock` (and the log
   folder), and each dock's `SnugHarbor/` → `Restock/`.
3. Put `harbor.db` back as `restockd.db`, from the backup in `SnugHarbor.pre-migration-<time>/` (it has the original
   database), and `stores.json` back from `stockpile.json.pre-snugharbor`.
4. Re-enable the old jobs: `sudo launchctl enable system/io.github.atiannicelli.restock.daemon` (and `.helper`), and open
   Restock.app.

## After it works

Once a few days have passed without trouble: remove Restock.app, `sudo dscl . -delete /Users/_restock` (and the group),
the old symlink, and the `.pre-migration-*` and `*.pre-snugharbor` backups.
