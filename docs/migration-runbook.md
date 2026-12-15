# Migrating a Restock install to Snug Harbor

This is the one-time, in-place migration for an existing Restock Mac (the mini). It keeps all stowed content where it
is: nothing is downloaded again and no content bytes are copied. The contract is in
[naming-migration.md](naming-migration.md); this is the procedure.

## Order of operations (cutover)

Do these in order. Each step says how to tell it worked.

1. **Merge the stack**: #28, #29, #30 and the cutover PR, with CI green on `main`. The catalog job on `main` republishes
   the signed catalog to the `gh-pages` branch.
2. **Rename the repository** (Settings › General, or `gh repo rename snug-harbor --repo atiannicelli/restock`). GitHub
   redirects the old web, API and git URLs, and carries issues, PRs, secrets and variables across. The Pages site moves
   to `https://atiannicelli.github.io/snug-harbor/` by itself, because it is served from `gh-pages`. The old Pages
   address stops answering: project Pages sites are not redirected. Then point your checkout at the new name:
   `git remote set-url origin git@github.com:atiannicelli/snug-harbor.git`.
3. **Check it**: `packaging/scripts/check-cutover.sh`. It must print no `FAIL`: the repository has its new name, and the
   catalog at the new Pages address is signed by the key this build trusts. The `INFO` lines (old address gone, no
   appcast, no tap) are expected at this point.
4. **Migrate the mini** with the procedure below. `harbord migrate` rewrites the catalog URL saved in its settings from
   the old Pages address to the new one, so the mini keeps syncing the catalog.
5. **Before the first release only**: create the tap repository `atiannicelli/homebrew-snug-harbor` and add the
   `HOMEBREW_TAP_TOKEN` secret. Until the token exists the release job skips the cask update, so this does not block
   anything. No cask has ever been published, so there is no old cask to alias. The release job also publishes
   `appcast.xml` to the new Pages address.

**Why no mirror of the old Pages address.** There has been no release, so the mini is the only install. An old address
could only be kept alive by creating a new repository called `restock` just to serve files, which would also break
GitHub's redirect from the old repository URL. Renaming the saved URL during the migration does the job without that.
If an install is ever found still using the old address, it keeps working from its bundled catalog and shows a
"manifest sync failed" alert; setting the new URL in Settings fixes it.

The signing key is unchanged (`catalog/snug-harbor-catalog.pub`, the `CATALOG_PUBKEY` variable and the
`CATALOG_MINISIGN_*` secrets keep their names and values), so every catalog already published still verifies.

## What the migrator does, and does not do

`harbord migrate` (run as root):

- stops and disables the old Restock launchd jobs;
- takes a small backup next to the new state folder: `…/SnugHarbor.pre-migration-<time>/` holds the database (with its
  WAL files), the settings files, and Jellyfin's config and databases. It skips the big trees (Immich data, models,
  caches);
- **renames** the state folder `/Library/Application Support/Restock` to `…/SnugHarbor` and the log folder to
  `/Library/Logs/SnugHarbor`, and leaves a symlink at the old state path (see risks);
- renames `restockd.db` to `harbor.db` and rewrites it: document kinds, JSON keys, enum values, paths, and the catalog
  URL when it is still the old default;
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
volume under `/Volumes` is checked anyway). Then:

1. Open Snug Harbor.app and let it register the background items. Approve them in System Settings › General › Login Items
   & Extensions.
2. **Give it Full Disk Access** (System Settings › Privacy & Security › Full Disk Access, `+`, add
   `/Applications/SnugHarbor.app`). Without it macOS answers `operation not permitted` for everything on an external
   drive, so every item on it fails to serve. The old Restock grant does not carry over, and an ad-hoc-signed build
   needs the grant again after every rebuild.
3. Restart the daemon: `sudo launchctl kickstart -k system/io.github.atiannicelli.snug-harbor.daemon` (or restart the Mac).

If the migrator stops early, run it again: it resumes from where it stopped.

## Verify

- `http://harbor.local` serves the portal. `restock.local` no longer answers.
- Stores shows every item it showed before, all `ready`, with the same versions and sizes.
- **Jobs and the Logbook:** no stow or resupply job was queued, and the Logbook still has the old entries.
- No download started: no item shows `stowing` or `resupplying`, and the queue is empty.
- Jellyfin shows the same number of movies, and a movie you watched is still marked watched.
- Immich is running and shows the same number of photos, and Alex and Kathleen can still sign in.
- `ls /Volumes/Disko/SnugHarbor` shows `stores.json`, `library/`, `Media/`; `stockpile.json.pre-snugharbor` is the
  backup of the old inventory.
- `ls -ld /Library/Application\ Support/SnugHarbor` is owned by `_harbor`, and `run/` inside it is `_harbor:admin` mode 750
  (the app is an admin user and reaches the daemon's socket through that group).
- `launchctl print system/io.github.atiannicelli.snug-harbor.daemon` is running as `_harbor`.

## Known risks

- **A new build is a new identity to macOS.** After installing any rebuilt, ad-hoc-signed app, Full Disk Access has to be
  granted again, or drive content stops serving.

- **Immich's container runtime.** Apple's container runtime keeps metadata under the state folder. If any of it holds
  absolute paths into the old folder, the symlink at the old path keeps them working. If Immich does not start, do
  not delete anything: the Postgres volume is in `SnugHarbor/container/volumes/`, and Immich's own backups are in
  `SnugHarbor/immich-backups/`.
- **Jellyfin ids.** Jellyfin derives item ids from paths. The migrator rewrites its databases so ids survive; check that
  watch history is intact before removing the backup.
- **Accounts created before the rename** keep their `@restock.local` emails and keep working. A person removed before
  the rename and added again gets a new account.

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
