#!/bin/bash
# Notarizes and staples SnugHarbor.app or the DMG. Release builds do both: the app first, so it carries its own ticket
# and passes Gatekeeper offline after it's copied out of the DMG, then the DMG.
#
# Credentials, either an App Store Connect API key (preferred):
#   NOTARY_KEY_ID, NOTARY_ISSUER_ID, NOTARY_KEY_FILE (path to the AuthKey_XXXX.p8)
# or an Apple ID with an app-specific password:
#   NOTARY_APPLE_ID, NOTARY_PASSWORD, APPLE_TEAM_ID
#
# Usage: notarize.sh <SnugHarbor.app | SnugHarbor.dmg>
set -euo pipefail
target="${1:?usage: notarize.sh <SnugHarbor.app | SnugHarbor.dmg>}"

if [[ -n "${NOTARY_KEY_ID:-}" ]]; then
    creds=(--key "${NOTARY_KEY_FILE:?}" --key-id "$NOTARY_KEY_ID" --issuer "${NOTARY_ISSUER_ID:?}")
elif [[ -n "${NOTARY_APPLE_ID:-}" ]]; then
    creds=(--apple-id "$NOTARY_APPLE_ID" --password "${NOTARY_PASSWORD:?}" --team-id "${APPLE_TEAM_ID:?}")
else
    echo "notarize: set NOTARY_KEY_ID/NOTARY_ISSUER_ID/NOTARY_KEY_FILE or NOTARY_APPLE_ID/NOTARY_PASSWORD/APPLE_TEAM_ID" >&2
    exit 1
fi

submit="$target"
tmp=""
if [[ -d "$target" ]]; then
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT
    submit="$tmp/$(basename "$target" .app).zip"
    ditto -c -k --keepParent "$target" "$submit"
fi

result="$(xcrun notarytool submit "$submit" "${creds[@]}" --wait --timeout 1h --output-format json)"
echo "$result"
id="$(plutil -extract id raw - <<<"$result")"
status="$(plutil -extract status raw - <<<"$result")"
if [[ "$status" != Accepted ]]; then
    xcrun notarytool log "$id" "${creds[@]}" || true
    echo "notarize: $target was not accepted ($status)" >&2
    exit 1
fi
xcrun stapler staple "$target"
xcrun stapler validate "$target"
