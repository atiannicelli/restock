# Packaging

Everything that turns the source tree into a signed, notarized `Restock.app`, its DMG, the Homebrew cask, the Sparkle
update feed and the signed catalog on GitHub Pages. The root [`Makefile`](../Makefile) drives it, and
[`.github/workflows/release.yml`](../.github/workflows/release.yml) runs it in CI.

## Building locally

```sh
make                # build/Restock-<version>.dmg, ad-hoc signed
make test           # app tests, and restockd's when restockd/ is there
make mock           # run the app against the mock admin API (MOCK_ARGS="--frozen" for a still scene)
make snapshots      # render the main screens against the mock into build/snapshots
make clean
```

You need Xcode 26 or later on an Apple silicon Mac, plus Go (for restockd), Node 24 (for the portal) and
[uv](https://docs.astral.sh/uv/). The build goes in order: the portal (`portal/dist`), restockd with the portal and the
catalog public key built in, the signed catalog, the app, then the bundle, signing and the DMG. A part that isn't in
the tree yet is skipped with a warning, so `make` works with only `app/`.

A local build is ad-hoc signed, so it runs only on the Mac that built it. Every build's restockd trusts the real catalog
key in `catalog/restock-catalog.pub`. Without `CATALOG_KEY_FILE`, `make` can't sign the tree's `catalog/`, so it
downloads the published catalog, checks its signature and bundles that; the app then also accepts catalog updates.
`make DEV_CATALOG=1` builds offline instead, or tries catalog edits: it creates a throwaway key in `build/keys/`, signs
the tree's catalog with it and builds that key into restockd, so the build won't accept the published catalog.

Don't register a local build's LaunchDaemon on a Mac you care about. It runs system-wide as `_restock`, and macOS ties
its approval to the app's signature, which changes with every ad-hoc build.

### Variables

| Variable | Default | Used for |
|---|---|---|
| `VERSION` | the `vX.Y.Z` tag on `HEAD`, else `0.1.0` | `CFBundleShortVersionString`, restockd's version, the DMG name |
| `BUILD_NUMBER` | `git rev-list --count HEAD` | `CFBundleVersion`; Sparkle compares this |
| `CODESIGN_IDENTITY` | `-` (ad-hoc) | `codesign --sign`; a Developer ID adds the hardened runtime and a timestamp |
| `CODESIGN_KEYCHAIN` | | the keychain holding the identity |
| `CATALOG_KEY_FILE`, `MINISIGN_PASSWORD` | none: bundle the published catalog | signing the tree's `catalog/` |
| `CATALOG_PUBKEY` | the `.pub` next to `CATALOG_KEY_FILE`, else `catalog/restock-catalog.pub` | the bare `RW…` key restockd trusts |
| `CATALOG_URL` | `https://atiannicelli.github.io/restock/catalog/v1/` | where `make` downloads the published catalog |
| `DEV_CATALOG=1` | | sign the tree's catalog with a throwaway key instead of downloading |
| `CATALOG_REGIONS` | `catalog/regions.json` (the box-only fallback); empty for none | a `regions.json` to sign and ship with the catalog |
| `SPARKLE_PUBLIC_KEY` | | `SUPublicEDKey`; without it the app doesn't check for updates |
| `RESTOCKD_DIR`, `PORTAL_DIR` | `restockd/`, `portal/` | building against another checkout |
| `RESTOCK_RELEASE=1` | | turns every skip and fallback into an error |

## Layout

```text
Restock.app/Contents/
  Info.plist                       LSUIElement, macOS 26, Sparkle feed and key
  MacOS/Restock                    the menu-bar app
  MacOS/restockd                   the daemon, with the portal embedded
  MacOS/restock-helper             the root helper the app calls over XPC
  Frameworks/Sparkle.framework
  Library/LaunchDaemons/io.github.atiannicelli.restock.daemon.plist
  Library/LaunchDaemons/io.github.atiannicelli.restock.helper.plist
  Resources/AppIcon.icns
  Resources/THIRD_PARTY_NOTICES.txt  licences of everything bundled, shown in Settings > About
  Resources/catalog/               catalog.json and its .minisig, for first-run setup offline
```

| Path | What it is |
|---|---|
| `macos/Info.plist` | The app's Info.plist; the build fills in the version and Sparkle key |
| `macos/io.github.atiannicelli.restock.daemon.plist` | The LaunchDaemon the app registers with `SMAppService.daemon(plistName:)`. It runs `Contents/MacOS/restockd` as `_restock`, restarts it if it exits and gives it 60 seconds to stop its services |
| `macos/io.github.atiannicelli.restock.helper.plist` | `restock-helper`'s LaunchDaemon, registered the same way. It runs as root only on demand: launchd starts it when the app connects to its Mach service, and it exits after 30 seconds without a call |
| `macos/Restock.entitlements` | Empty: the app isn't sandboxed, because it registers a daemon and talks to its socket under `/Library` |
| `macos/make-icon.swift` | Draws the app icon |
| `scripts/` | The build, sign, DMG, notarize, catalog and Pages steps the Makefile and CI call |
| `catalog/build_catalog.py` | An unsigned catalog builder, used only when restockd isn't in the tree |
| `sparkle/appcast.py` | Signs a DMG with Sparkle's `sign_update` and adds it to `appcast.xml` |
| `homebrew/` | The cask template and the script that fills in the version and checksum |
| `notices/` | Licence texts the notices generator can't find in the dependencies themselves: DuckDB's third-party licences and npm packages published without a licence file |

### Third-party notices

`THIRD_PARTY_NOTICES.txt` at the repository root lists the licence of every dependency Restock ships: the Go modules
linked into restockd (including the vendored go-pmtiles and the DuckDB static library), the npm packages bundled into
the portal, and the Swift packages in the app. The app shows it under Settings > About and the portal links it from
its Sources page. Regenerate it after changing dependencies:

```sh
(cd restockd && go mod download) && (cd portal && npm ci) && (cd app && swift package resolve)
python3 scripts/generate_notices.py
```

The `notices` workflow fails when the file is stale. When restockd moves to a new DuckDB release, refresh
`notices/duckdb.txt` with `python3 scripts/generate_notices.py --refresh-duckdb`. A new Swift package must be listed in
the generator as shipped or build-only, and an npm package without a licence file needs its text in `notices/npm/`.

## Releasing

Push a tag:

```sh
git tag v0.2.0 && git push origin v0.2.0
```

`release.yml` then builds with `RESTOCK_RELEASE=1 make release`, which signs with the Developer ID, notarizes and
staples the app on its own (so it passes Gatekeeper offline once copied out of the DMG), builds the DMG, and notarizes
and staples that too. It attaches the DMG to a GitHub release, adds it to `appcast.xml` on GitHub Pages and pushes the
updated cask to the tap. A tag with a hyphen (`v0.2.0-beta.1`) makes a GitHub prerelease and skips the appcast and the
cask.

Separately, every merge to `main` that touches `catalog/` validates the items, builds `catalog.json` with restockd's
builder, signs it and publishes it to `https://atiannicelli.github.io/restock/catalog/v1/`. The catalog job is skipped
until `restockd/` is on `main`, because restockd's builder does the signing.

[`.github/workflows/regions.yml`](../.github/workflows/regions.yml) runs twice a week and on manual dispatch. When
Overture's STAC catalog has a release newer than the published `regions.json`, or that file has no polygons, it runs
`restockd catalog regions` with geometry (about 4.6 GB of reads), then rebuilds, signs and publishes the catalog with
it, because `restockd` fetches `regions.json` only when `catalog.json` changes. The catalog job keeps that published
file unless the committed box-only `catalog/regions.json` has a newer release, so a catalog edit doesn't drop the
polygons. Dispatch with `force` to rebuild the same release.

GitHub Pages serves the `gh-pages` branch, which all three workflows write to:

```text
appcast.xml                 the Sparkle feed (SUFeedURL)
catalog/v1/catalog.json     and catalog.json.minisig, regions.json, regions.json.minisig
```

### One-time setup

1. **Apple Developer Program.** Join it as an individual or organisation. The Account Holder creates a **Developer ID
   Application** certificate (Xcode → Settings → Accounts → Manage Certificates → + → Developer ID Application).
   Export it with its private key from Keychain Access as a `.p12` with a password.
2. **Notarization.** In App Store Connect → Users and Access → Integrations → App Store Connect API, create a Team key
   with the Developer role and download `AuthKey_<id>.p8` (you can only download it once). Note the key ID and the
   issuer ID. An Apple ID with an app-specific password also works; set `NOTARY_APPLE_ID`, `NOTARY_PASSWORD` and
   `APPLE_TEAM_ID` instead.
3. **Sparkle key.** After `make` has fetched Sparkle, run `app/.build/artifacts/sparkle/Sparkle/bin/generate_keys` on
   your Mac. It stores the private key in your login keychain and prints the public key. Export the private key with
   `generate_keys -x sparkle-private.key`. Keep a backup: without it, installed copies can never be updated again.
4. **Catalog key.** Done. The public key is committed as `catalog/restock-catalog.pub`, and every build trusts it. The
   `CATALOG_MINISIGN_KEY` and `CATALOG_MINISIGN_PASSWORD` secrets and the `CATALOG_PUBKEY` variable are set. The backup
   is in the maintainer's login keychain, account `restock`: `restock-catalog-minisign-key` holds the base64 of
   `restock-catalog.key` and `restock-catalog-minisign-password` its password. To sign locally, restore it with
   `security find-generic-password -a restock -s restock-catalog-minisign-key -w | base64 -D > restock-catalog.key`
   and pass `CATALOG_KEY_FILE` and `MINISIGN_PASSWORD`. Every restockd trusts only this key, so don't lose it. To
   replace it, run `restockd catalog keygen --out restock-catalog` with `MINISIGN_PASSWORD` set, then update the
   committed `.pub`, the secrets and the variable together. Builds made before the change won't accept catalogs signed
   with the new key.
5. **GitHub Pages.** Done. Pages serves `gh-pages` from `/ (root)`, which already holds the signed catalog under
   `catalog/v1/` and a `.nojekyll`.
6. **Homebrew tap.** Create `atiannicelli/homebrew-restock` with a `Casks/` folder, and a fine-grained token with
   Contents read and write on that repository only. Then `brew install --cask atiannicelli/restock/restock` works.
   Getting into homebrew/cask itself, for a plain `brew install --cask restock`, is a separate submission once the app
   is notable enough.
7. Add the secrets and variables below under Settings → Secrets and variables → Actions.

### Secrets

| Secret | Value |
|---|---|
| `DEVELOPER_ID_P12` | `base64 -i DeveloperID.p12` |
| `DEVELOPER_ID_P12_PASSWORD` | the `.p12` export password |
| `KEYCHAIN_PASSWORD` | any random string; protects the runner's temporary keychain |
| `NOTARY_KEY_ID` | the App Store Connect API key ID |
| `NOTARY_ISSUER_ID` | the issuer ID shown above the keys |
| `NOTARY_KEY_P8` | the contents of `AuthKey_<id>.p8` |
| `NOTARY_APPLE_ID`, `NOTARY_PASSWORD`, `APPLE_TEAM_ID` | only if you notarize with an Apple ID instead of an API key |
| `SPARKLE_ED_PRIVATE_KEY` | the contents of `sparkle-private.key` |
| `CATALOG_MINISIGN_KEY` | the contents of `restock-catalog.key` |
| `CATALOG_MINISIGN_PASSWORD` | its password |
| `HOMEBREW_TAP_TOKEN` | the tap token; without it the cask step is skipped |

### Variables

| Variable | Value |
|---|---|
| `SPARKLE_PUBLIC_KEY` | the public key `generate_keys` printed |
| `CATALOG_PUBKEY` | the second line of `catalog/restock-catalog.pub` (`RW…`) |
| `CODESIGN_IDENTITY` | optional; defaults to `Developer ID Application`, which matches the one identity in the temporary keychain |
| `HOMEBREW_TAP` | optional; defaults to `<owner>/homebrew-restock` |

Workflows can't read secrets from forks' pull requests, and `release.yml` only runs on `main` and on tags, so pull
requests build ad-hoc DMGs with `app.yml` and never touch the signing keys.

Every job that uses these secrets (in `release.yml` and `regions.yml`) runs in the `release` environment, which GitHub
creates on the first run. Repository-level secrets work there as they are. To protect them further, move the secrets
into the environment (Settings → Environments → release) and limit its deployment branches and tags to `main` and
`v*`; required reviewers there would also gate every catalog publish. Only the jobs that push to this repository get
`contents: write`; every other job reads it with `contents: read`, and checkouts that don't push keep no credentials.

## Installing on a Mac

The DMG holds `Restock.app` and a link to Applications. On first launch the app walks through the server-readiness
checklist and asks before it registers `restockd` with `SMAppService`; macOS then asks the user to allow it in System
Settings → General → Login Items & Extensions. Uninstalling from the app unregisters the daemon. The Homebrew cask's
`uninstall` stops the daemon too, and `zap` removes Restock's settings and state under `/Library/Application
Support/Restock` and `/Library/Logs/Restock`, but never the stockpile in `<volume>/Restock/`.

The LaunchDaemon runs as `_restock`, which the privileged helper creates before the daemon is registered (see
[Process model and supervision](../docs/architecture.md#process-model-and-supervision)).

## restock-helper

`restock-helper` does the few setup steps that need root, and nothing else. The app registers it with `SMAppService`
before restockd, then asks it over XPC to:

- **prepare the service:** create the hidden `_restock` user and group (a free ID in 400–499, the same number for both
  when it can), then `/Library/Application Support/Restock` and `/Library/Logs/Restock` owned by them;
- **adopt a volume:** for `/` that's `/Users/Shared/Restock`, for `/Volumes/<name>` it's `/Volumes/<name>/Restock`. It
  turns off "Ignore ownership on this volume", creates `Restock/staging/` owned by `_restock`, keeps `staging/` out of
  Spotlight and Time Machine, and refuses network, read-only, non-APFS/HFS+ volumes and symbolic links;
- **apply a readiness setting** the user agreed to in the checklist: `autorestart` (`pmset -a autorestart 1`),
  `no_sleep` (`pmset -a sleep 0 disksleep 0 womp 1`), `automount` (`AutomountDisksWithoutUserLogin`), `ups_halt`
  (`pmset -u haltlevel 20 haltremain 10`) and `firewall_allow` (allows the bundled restockd through the application
  firewall).

It accepts a connection only when the caller is an admin user and its code signature satisfies a requirement it then
pins on the connection, so the OS checks every message. A Developer ID build requires `anchor apple generic`,
identifier `io.github.atiannicelli.restock` and the helper's own team. An ad-hoc build has no team, so it requires the
cdhash of the exact `Restock.app` it ships in, which means only that build of the app can call it. The app holds the
helper to identifier `io.github.atiannicelli.restock.helper` (and the team, when it has one). Rejections are logged
under the `io.github.atiannicelli.restock.helper` subsystem.

### Dry run

Every command it runs goes through one runner, so `--dry-run` prints exactly what it would do. Read-only queries
(`dscl -read`, `dscl -list`) still run, and are printed as comments; nothing that changes the system runs. No root is
needed:

```sh
H=build/Restock.app/Contents/MacOS/restock-helper
$H --dry-run prepare-service
$H --dry-run adopt-volume /Volumes/Stockpile
$H --dry-run apply no_sleep            # autorestart, no_sleep, automount, ups_halt, firewall_allow
$H --version
```

### Testing it as root

The unit tests run every action and the caller check against a recording fake, and drive the real XPC service through
an anonymous listener, but nothing in CI runs it as root. Before a release that changes the helper, test it by hand
on a disposable Mac or VM with an APFS test drive attached, never on a Mac you rely on:

1. **Build and install:** `make`, then copy `build/Restock.app` to `/Applications` (a release DMG works too).
2. **Record what you'll change,** so you can put it back: `pmset -g custom > ~/pmset-before.txt`,
   `defaults read /Library/Preferences/SystemConfiguration/autodiskmount > ~/automount-before.txt 2>&1`,
   `/usr/libexec/ApplicationFirewall/socketfilterfw --listapps > ~/firewall-before.txt`.
3. **Dry run** each action as above, and check the commands.
4. **Run the CLI as root:** `sudo /Applications/Restock.app/Contents/MacOS/restock-helper prepare-service`, then check
   `dscl . -read /Users/_restock` (UniqueID, PrimaryGroupID, `UserShell /usr/bin/false`, `IsHidden 1`),
   `dscl . -read /Groups/_restock` and `ls -ld "/Library/Application Support/Restock" /Library/Logs/Restock` (both
   `_restock _restock`, `drwxr-xr-x`). Run it again: it should change nothing and succeed.
5. **Adopt a volume:** turn on "Ignore ownership on this volume" for the test drive in the Finder, then
   `sudo …/restock-helper adopt-volume /Volumes/<name>`. Check that `diskutil info /Volumes/<name>` shows
   `Owners: Enabled`, that `ls -lan /Volumes/<name>/Restock` is owned by `_restock`, that
   `staging/.metadata_never_index` exists and that `tmutil isexcluded /Volumes/<name>/Restock/staging` says excluded.
   Try `/tmp`, an exFAT drive and a `Restock` symlink: each should fail without changing anything.
6. **Go through the app:** delete the account (step 9), open Restock and install the background service from
   onboarding. Approve it in System Settings → General → Login Items & Extensions. Then check
   `sudo launchctl print system/io.github.atiannicelli.restock.helper` (on demand, not running once idle), that
   `_restock` exists again, and that `sudo launchctl print system/io.github.atiannicelli.restock.daemon` shows restockd
   running as `_restock`. Adopt the test drive and apply each fix in the readiness checklist, watching
   `log stream --predicate 'subsystem == "io.github.atiannicelli.restock.helper"' --info`; each action logs `done`.
   About 30 seconds after the last call the helper should exit.
7. **Check it refuses other callers:** `/Applications/Restock.app/Contents/MacOS/restock-helper --ping` connects as
   a client that isn't Restock.app and should print "refused", with a `rejected pid` line in the log. Run it again from a
   standard (non-admin) account. A copy of `Restock.app` built separately (a different cdhash, for ad-hoc builds)
   should also be refused.
8. **Remove it from the app:** Settings → Uninstall. Both jobs should disappear from `launchctl print system`.
9. **Clean up:** `sudo dscl . -delete /Users/_restock`, `sudo dscl . -delete /Groups/_restock`,
   `sudo rm -rf "/Library/Application Support/Restock" /Library/Logs/Restock /Users/Shared/Restock` and the test
   drive's `Restock/`, then restore the settings from step 2 (for example `sudo pmset -a autorestart 0 sleep <n>`,
   `sudo defaults delete /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin`, and
   `sudo /usr/libexec/ApplicationFirewall/socketfilterfw --remove /Applications/Restock.app/Contents/MacOS/restockd`).
