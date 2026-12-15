#!/bin/bash
# Signs SnugHarbor.app from the inside out: Sparkle's helpers, Sparkle, harbord, harbor-helper, then the app.
#
# Each bundled executable gets its own identifier. harbor-helper's matters: the app only talks to a helper whose
# signature says io.github.atiannicelli.snug-harbor.helper (and, for Developer ID builds, the app's team). The helper in
# turn trusts the app by team, or, for ad-hoc builds, by the cdhash of the app it ships in, so the app is signed last.
#
#   CODESIGN_IDENTITY  "Developer ID Application: Name (TEAMID)" for releases; "-" (ad-hoc, the default) for local
#                      builds, which run on this Mac but are rejected by Gatekeeper elsewhere.
#   CODESIGN_KEYCHAIN  keychain holding the identity (optional; CI uses a temporary one)
#
# Developer ID builds get the hardened runtime and a secure timestamp, which notarization requires. Ad-hoc builds skip
# both: library validation would refuse an ad-hoc Sparkle.framework, and there is no timestamp server to use.
#
# Usage: sign.sh <SnugHarbor.app>
set -euo pipefail
app="${1:?usage: sign.sh <SnugHarbor.app>}"
identity="${CODESIGN_IDENTITY:--}"
sparkle="$app/Contents/Frameworks/Sparkle.framework/Versions/B"

opts=(--force --sign "$identity")
[[ -n "${CODESIGN_KEYCHAIN:-}" ]] && opts+=(--keychain "$CODESIGN_KEYCHAIN")
[[ "$identity" != "-" ]] && opts+=(--timestamp --options runtime)

sign() { codesign "${opts[@]}" "$@"; }

sign "$sparkle/XPCServices/Installer.xpc"
sign --preserve-metadata=entitlements "$sparkle/XPCServices/Downloader.xpc"
sign "$sparkle/Autoupdate"
sign "$sparkle/Updater.app"
sign "$app/Contents/Frameworks/Sparkle.framework"
if [[ -f "$app/Contents/MacOS/harbord" ]]; then
    sign --identifier io.github.atiannicelli.snug-harbor.harbord "$app/Contents/MacOS/harbord"
fi
sign --identifier io.github.atiannicelli.snug-harbor.helper "$app/Contents/MacOS/harbor-helper"
sign --entitlements "$(dirname "$0")/../macos/SnugHarbor.entitlements" "$app"

codesign --verify --deep --strict "$app"
echo "sign: $app signed with ${identity/#-/ad-hoc identity}"
