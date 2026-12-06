#!/bin/bash
# Assembles Restock.app from the SwiftPM release build, restockd, the LaunchDaemon plists and the bundled catalog:
#
#   Restock.app/Contents/
#     Info.plist
#     MacOS/Restock                      menu-bar app
#     MacOS/restockd                     daemon, run by launchd as _restock
#     MacOS/restock-helper               root helper, started by launchd when the app calls it over XPC
#     Frameworks/Sparkle.framework
#     Library/LaunchDaemons/io.github.atiannicelli.restock.daemon.plist
#     Library/LaunchDaemons/io.github.atiannicelli.restock.helper.plist
#     Resources/AppIcon.icns
#     Resources/THIRD_PARTY_NOTICES.txt  licences of the bundled software, shown in Settings > About
#     Resources/catalog/                 catalog.json(.minisig), regions.json(.minisig)
#
#   APP_BIN_DIR         SwiftPM release products (default: swift build --show-bin-path)
#   RESTOCKD_BIN        restockd binary (default: restockd/bin/restockd)
#   CATALOG_DIR         signed catalog to bundle (default: build/catalog)
#   CATALOG_PUBKEY      the key restockd trusts, to check the bundled catalog against (default: see catalog-pubkey.sh)
#   SPARKLE_PUBLIC_KEY  EdDSA public key; Sparkle is off without it
#   VERSION, BUILD_NUMBER
#   RESTOCK_RELEASE=1   fail when restockd or the signed catalog is missing
#
# Usage: build-app.sh <out dir>   (writes <out dir>/Restock.app)
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
out="${1:?usage: build-app.sh <out dir>}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
app="$out/Restock.app"
contents="$app/Contents"

bin_dir="${APP_BIN_DIR:-$(cd "$root/app" && swift build -c release --arch arm64 --product Restock --show-bin-path)}"
restockd_bin="${RESTOCKD_BIN:-$root/restockd/bin/restockd}"
catalog_dir="${CATALOG_DIR:-$root/build/catalog}"
read -r version build < <("$here/version.sh")
release="${RESTOCK_RELEASE:-}"

fail() { echo "build-app: $*" >&2; exit 1; }
warn() { echo "build-app: warning: $*" >&2; }

[[ -x "$bin_dir/Restock" ]] || fail "$bin_dir/Restock not found; run: cd app && swift build -c release --arch arm64 --product Restock"
[[ -x "$bin_dir/restock-helper" ]] ||
    fail "$bin_dir/restock-helper not found; run: cd app && swift build -c release --arch arm64 --product restock-helper"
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

ditto "$bin_dir/Restock" "$contents/MacOS/Restock"
ditto "$bin_dir/restock-helper" "$contents/MacOS/restock-helper"
ditto "$bin_dir/Sparkle.framework" "$contents/Frameworks/Sparkle.framework"
# The headers and module map are for building against Sparkle, not for running it.
rm -rf "$contents/Frameworks/Sparkle.framework/Versions/B/"{Headers,PrivateHeaders,Modules} \
    "$contents/Frameworks/Sparkle.framework/"{Headers,PrivateHeaders,Modules}

if [[ -x "$restockd_bin" ]]; then
    ditto "$restockd_bin" "$contents/MacOS/restockd"
    grep -q arm64 <<<"$(lipo -archs "$contents/MacOS/restockd")" || fail "$restockd_bin is not an arm64 binary"
elif [[ "$release" == 1 ]]; then
    fail "$restockd_bin not found"
else
    warn "$restockd_bin not found; the bundle has no daemon (build restockd first with: make restockd)"
fi
cp "$root/packaging/macos/io.github.atiannicelli.restock.daemon.plist" \
    "$root/packaging/macos/io.github.atiannicelli.restock.helper.plist" "$contents/Library/LaunchDaemons/"

if [[ -f "$catalog_dir/catalog.json" ]]; then
    mkdir -p "$contents/Resources/catalog"
    for f in catalog.json catalog.json.minisig regions.json regions.json.minisig; do
        [[ -f "$catalog_dir/$f" ]] && cp "$catalog_dir/$f" "$contents/Resources/catalog/"
    done
    [[ -f "$catalog_dir/catalog.json.minisig" ]] || warn "the bundled catalog is unsigned; restockd will ignore it"
    pub="$("$here/catalog-pubkey.sh")"
    if [[ -x "$contents/MacOS/restockd" && -f "$catalog_dir/catalog.json.minisig" && -n "$pub" ]]; then
        "$contents/MacOS/restockd" catalog verify --dir "$contents/Resources/catalog" --pubkey "$pub" >/dev/null ||
            fail "the bundled catalog isn't signed by $pub, so restockd would ignore it"
    fi
elif [[ "$release" == 1 ]]; then
    fail "$catalog_dir/catalog.json not found"
else
    warn "$catalog_dir/catalog.json not found; the bundle has no catalog"
fi
if [[ "$release" == 1 && ! -f "$contents/Resources/catalog/catalog.json.minisig" ]]; then
    fail "releases must bundle a signed catalog"
fi

icon_cache="$root/build/AppIcon.icns"
if [[ ! -f "$icon_cache" || "$root/packaging/macos/make-icon.swift" -nt "$icon_cache" ]]; then
    iconset="$(mktemp -d)/AppIcon.iconset"
    swift "$root/packaging/macos/make-icon.swift" "$iconset"
    mkdir -p "$(dirname "$icon_cache")"
    iconutil -c icns "$iconset" -o "$icon_cache"
    rm -rf "$(dirname "$iconset")"
fi
cp "$icon_cache" "$contents/Resources/AppIcon.icns"
cp "$root/THIRD_PARTY_NOTICES.txt" "$contents/Resources/"

plutil -lint -s "$plist" "$contents/Library/LaunchDaemons/"*.plist
echo "build-app: $app ($version, build $build)"
