#!/bin/bash
# Assembles SnugHarbor.app from the SwiftPM release build, harbord, the LaunchDaemon plists and the bundled catalog:
#
#   SnugHarbor.app/Contents/
#     Info.plist
#     MacOS/SnugHarbor                      menu-bar app
#     MacOS/harbord                     daemon, run by launchd as _harbor
#     MacOS/harbor-helper               root helper, started by launchd when the app calls it over XPC
#     Frameworks/Sparkle.framework
#     Library/LaunchDaemons/io.github.atiannicelli.snug-harbor.daemon.plist
#     Library/LaunchDaemons/io.github.atiannicelli.snug-harbor.helper.plist
#     Resources/AppIcon.icns             from packaging/macos/AppIcon.iconset (see packaging/icon)
#     Resources/THIRD_PARTY_NOTICES.txt  licences of the bundled software, shown in Settings > About
#     Resources/catalog/                 catalog.json(.minisig), regions.json(.minisig)
#
#   APP_BIN_DIR         SwiftPM release products (default: swift build --show-bin-path)
#   HARBORD_BIN        harbord binary (default: harbord/bin/harbord)
#   CATALOG_DIR         signed catalog to bundle (default: build/catalog)
#   CATALOG_PUBKEY      the key harbord trusts, to check the bundled catalog against (default: see catalog-pubkey.sh)
#   SPARKLE_PUBLIC_KEY  EdDSA public key; Sparkle is off without it
#   VERSION, BUILD_NUMBER
#   HARBOR_RELEASE=1   fail when harbord or the signed catalog is missing
#
# Usage: build-app.sh <out dir>   (writes <out dir>/SnugHarbor.app)
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
out="${1:?usage: build-app.sh <out dir>}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
app="$out/SnugHarbor.app"
contents="$app/Contents"

bin_dir="${APP_BIN_DIR:-$(cd "$root/app" && swift build -c release --arch arm64 --product SnugHarbor --show-bin-path)}"
harbord_bin="${HARBORD_BIN:-$root/harbord/bin/harbord}"
catalog_dir="${CATALOG_DIR:-$root/build/catalog}"
read -r version build < <("$here/version.sh")
release="${HARBOR_RELEASE:-}"

fail() { echo "build-app: $*" >&2; exit 1; }
warn() { echo "build-app: warning: $*" >&2; }

[[ -x "$bin_dir/SnugHarbor" ]] || fail "$bin_dir/SnugHarbor not found; run: cd app && swift build -c release --arch arm64 --product SnugHarbor"
[[ -x "$bin_dir/harbor-helper" ]] ||
    fail "$bin_dir/harbor-helper not found; run: cd app && swift build -c release --arch arm64 --product harbor-helper"
[[ -d "$bin_dir/Sparkle.framework" ]] || fail "$bin_dir/Sparkle.framework not found"
if [[ -z "${SPARKLE_PUBLIC_KEY:-}" ]]; then
    [[ "$release" == 1 ]] && fail "SPARKLE_PUBLIC_KEY is required for a release"
    warn "no SPARKLE_PUBLIC_KEY; the app won't check for updates"
fi

rm -rf "$app"
mkdir -p "$contents/MacOS" "$contents/Frameworks" "$contents/Resources" "$contents/Library/LaunchDaemons"

plist="$contents/Info.plist"
cp "$root/packaging/macos/Info.plist" "$plist"
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $version" -c "Set :CFBundleVersion $build" \
    -c "Set :SUPublicEDKey ${SPARKLE_PUBLIC_KEY:-}" "$plist"
printf 'APPL????' > "$contents/PkgInfo"

ditto "$bin_dir/SnugHarbor" "$contents/MacOS/SnugHarbor"
ditto "$bin_dir/harbor-helper" "$contents/MacOS/harbor-helper"
ditto "$bin_dir/Sparkle.framework" "$contents/Frameworks/Sparkle.framework"
# The headers and module map are for building against Sparkle, not for running it.
rm -rf "$contents/Frameworks/Sparkle.framework/Versions/B/"{Headers,PrivateHeaders,Modules} \
    "$contents/Frameworks/Sparkle.framework/"{Headers,PrivateHeaders,Modules}

if [[ -x "$harbord_bin" ]]; then
    ditto "$harbord_bin" "$contents/MacOS/harbord"
    grep -q arm64 <<<"$(lipo -archs "$contents/MacOS/harbord")" || fail "$harbord_bin is not an arm64 binary"
elif [[ "$release" == 1 ]]; then
    fail "$harbord_bin not found"
else
    warn "$harbord_bin not found; the bundle has no daemon (build harbord first with: make harbord)"
fi
cp "$root/packaging/macos/io.github.atiannicelli.snug-harbor.daemon.plist" \
    "$root/packaging/macos/io.github.atiannicelli.snug-harbor.helper.plist" "$contents/Library/LaunchDaemons/"

if [[ -f "$catalog_dir/catalog.json" ]]; then
    mkdir -p "$contents/Resources/catalog"
    for f in catalog.json catalog.json.minisig regions.json regions.json.minisig; do
        [[ -f "$catalog_dir/$f" ]] && cp "$catalog_dir/$f" "$contents/Resources/catalog/"
    done
    [[ -f "$catalog_dir/catalog.json.minisig" ]] || warn "the bundled catalog is unsigned; harbord will ignore it"
    pub="$("$here/catalog-pubkey.sh")"
    if [[ -x "$contents/MacOS/harbord" && -f "$catalog_dir/catalog.json.minisig" && -n "$pub" ]]; then
        "$contents/MacOS/harbord" catalog verify --dir "$contents/Resources/catalog" --pubkey "$pub" >/dev/null ||
            fail "the bundled catalog isn't signed by $pub, so harbord would ignore it"
    fi
elif [[ "$release" == 1 ]]; then
    fail "$catalog_dir/catalog.json not found"
else
    warn "$catalog_dir/catalog.json not found; the bundle has no catalog"
fi
if [[ "$release" == 1 && ! -f "$contents/Resources/catalog/catalog.json.minisig" ]]; then
    fail "releases must bundle a signed catalog"
fi

iconutil -c icns "$root/packaging/macos/AppIcon.iconset" -o "$contents/Resources/AppIcon.icns"
cp "$root/THIRD_PARTY_NOTICES.txt" "$contents/Resources/"

plutil -lint -s "$plist" "$contents/Library/LaunchDaemons/"*.plist
echo "build-app: $app ($version, build $build)"
