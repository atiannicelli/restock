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

A local build is ad-hoc signed, so it runs only on the Mac that built it. Without `CATALOG_KEY_FILE`, `make` creates a
throwaway catalog key in `build/keys/`, signs the bundled catalog with it and builds its public key into restockd. Such
a build has a working catalog but won't accept the published one, because that's signed with the real key.

Don't register a local build's LaunchDaemon on a Mac you care about. It runs system-wide as `_restock`, and macOS ties
its approval to the app's signature, which changes with every ad-hoc build.

### Variables

| Variable | Default | Used for |
|---|---|---|
| `VERSION` | the `vX.Y.Z` tag on `HEAD`, else `0.1.0` | `CFBundleShortVersionString`, restockd's version, the DMG name |
| `BUILD_NUMBER` | `git rev-list --count HEAD` | `CFBundleVersion`; Sparkle compares this |
| `CODESIGN_IDENTITY` | `-` (ad-hoc) | `codesign --sign`; a Developer ID adds the hardened runtime and a timestamp |
| `CODESIGN_KEYCHAIN` | | the keychain holding the identity |
| `CATALOG_KEY_FILE`, `MINISIGN_PASSWORD` | a dev key with an empty password | signing `catalog.json` |
| `CATALOG_PUBKEY` | the `.pub` next to the key | the bare `RW…` key restockd trusts |
| `CATALOG_REGIONS` | | a `regions.json` to sign and ship with the catalog |
| `SPARKLE_PUBLIC_KEY` | | `SUPublicEDKey`; without it the app doesn't check for updates |
| `RESTOCKD_DIR`, `PORTAL_DIR` | `restockd/`, `portal/` | building against another checkout |
| `RESTOCK_RELEASE=1` | | turns every skip and fallback into an error |

## Layout

```text
Restock.app/Contents/
  Info.plist                       LSUIElement, macOS 26, Sparkle feed and key
  MacOS/Restock                    the menu-bar app
  MacOS/restockd                   the daemon, with the portal embedded
  Frameworks/Sparkle.framework
  Library/LaunchDaemons/io.github.atiannicelli.restock.daemon.plist
  Resources/AppIcon.icns
  Resources/catalog/               catalog.json and its .minisig, for first-run setup offline
```

| Path | What it is |
|---|---|
| `macos/Info.plist` | The app's Info.plist; the build fills in the version and Sparkle key |
| `macos/io.github.atiannicelli.restock.daemon.plist` | The LaunchDaemon the app registers with `SMAppService.daemon(plistName:)`. It runs `Contents/MacOS/restockd` as `_restock`, restarts it if it exits and gives it 60 seconds to stop its services |
| `macos/Restock.entitlements` | Empty: the app isn't sandboxed, because it registers a daemon and talks to its socket under `/Library` |
| `macos/make-icon.swift` | Draws the app icon |
| `scripts/` | The build, sign, DMG, notarize, catalog and Pages steps the Makefile and CI call |
| `catalog/build_catalog.py` | An unsigned catalog builder, used only when restockd isn't in the tree |
| `sparkle/appcast.py` | Signs a DMG with Sparkle's `sign_update` and adds it to `appcast.xml` |
| `homebrew/` | The cask template and the script that fills in the version and checksum |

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

GitHub Pages serves the `gh-pages` branch, which both jobs write to:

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
4. **Catalog key.** From `restockd/`, run
   `MINISIGN_PASSWORD='<password>' go run -tags=sqlite_fts5 ./cmd/restockd catalog keygen --out restock-catalog`. It
   writes `restock-catalog.key` (encrypted with the password) and `restock-catalog.pub`, whose second line is the
   public key. Every released restockd trusts only this key, so keep a backup of it too.
5. **GitHub Pages.** After the first release or catalog publish creates `gh-pages`, set Settings → Pages → Source to
   *Deploy from a branch*, `gh-pages`, `/ (root)`.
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
| `CATALOG_PUBKEY` | the second line of `restock-catalog.pub` (`RW…`) |
| `CODESIGN_IDENTITY` | optional; defaults to `Developer ID Application`, which matches the one identity in the temporary keychain |
| `HOMEBREW_TAP` | optional; defaults to `<owner>/homebrew-restock` |

Workflows can't read secrets from forks' pull requests, and `release.yml` only runs on `main` and on tags, so pull
requests build ad-hoc DMGs with `app.yml` and never touch the signing keys.

## Installing on a Mac

The DMG holds `Restock.app` and a link to Applications. On first launch the app walks through the server-readiness
checklist and asks before it registers `restockd` with `SMAppService`; macOS then asks the user to allow it in System
Settings → General → Login Items & Extensions. Uninstalling from the app unregisters the daemon. The Homebrew cask's
`uninstall` stops the daemon too, and `zap` removes Restock's settings and state under `/Library/Application
Support/Restock` and `/Library/Logs/Restock`, but never the stockpile in `<volume>/Restock/`.

The LaunchDaemon runs as `_restock`, which the privileged helper creates before the daemon is registered (see
[Process model and supervision](../docs/architecture.md#process-model-and-supervision)).
