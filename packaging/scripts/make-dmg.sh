#!/bin/bash
# Packs SnugHarbor.app into a compressed DMG with an Applications shortcut, and signs it when CODESIGN_IDENTITY is a
# Developer ID (notarization needs a signed DMG; ad-hoc builds leave it unsigned).
#
# Usage: make-dmg.sh <SnugHarbor.app> <out.dmg>
set -euo pipefail
app="${1:?usage: make-dmg.sh <SnugHarbor.app> <out.dmg>}"
dmg="${2:?usage: make-dmg.sh <SnugHarbor.app> <out.dmg>}"
identity="${CODESIGN_IDENTITY:--}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
ditto "$app" "$stage/SnugHarbor.app"
ln -s /Applications "$stage/Applications"

mkdir -p "$(dirname "$dmg")"
rm -f "$dmg"
hdiutil create -quiet -volname SnugHarbor -srcfolder "$stage" -fs HFS+ -format UDZO -imagekey zlib-level=9 "$dmg"
if [[ "$identity" != "-" ]]; then
    opts=(--force --sign "$identity" --timestamp)
    [[ -n "${CODESIGN_KEYCHAIN:-}" ]] && opts+=(--keychain "$CODESIGN_KEYCHAIN")
    codesign "${opts[@]}" "$dmg"
fi
hdiutil verify -quiet "$dmg"
echo "make-dmg: $dmg ($(du -h "$dmg" | cut -f1))"
