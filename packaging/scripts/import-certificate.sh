#!/bin/bash
# CI only: imports the Developer ID Application certificate into a temporary keychain and prints its path.
#
#   DEVELOPER_ID_P12           base64 of the exported .p12 (certificate and private key)
#   DEVELOPER_ID_P12_PASSWORD  the .p12's export password
#   KEYCHAIN_PASSWORD          any random string; protects the temporary keychain
set -euo pipefail
keychain="${RUNNER_TEMP:-$(mktemp -d)}/restock-signing.keychain-db"
p12="$(dirname "$keychain")/developer-id.p12"
trap 'rm -f "$p12"' EXIT

base64 --decode <<<"${DEVELOPER_ID_P12:?}" > "$p12"
security create-keychain -p "${KEYCHAIN_PASSWORD:?}" "$keychain"
security set-keychain-settings -lut 21600 "$keychain"
security unlock-keychain -p "$KEYCHAIN_PASSWORD" "$keychain"
security import "$p12" -k "$keychain" -P "${DEVELOPER_ID_P12_PASSWORD:?}" -T /usr/bin/codesign -f pkcs12
security set-key-partition-list -S apple-tool:,apple: -s -k "$KEYCHAIN_PASSWORD" "$keychain" >/dev/null
# codesign only searches keychains on the search list.
search=("$keychain")
while IFS= read -r line; do
    line="${line//\"/}"
    search+=("${line#"${line%%[![:space:]]*}"}")
done < <(security list-keychains -d user)
security list-keychains -d user -s "${search[@]}"
security find-identity -v -p codesigning "$keychain" >&2
echo "$keychain"
