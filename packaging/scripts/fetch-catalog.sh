#!/bin/bash
# Downloads the published catalog.json and regions.json with their signatures and checks them against the key the
# build trusts, so a build without the private catalog key still bundles a catalog harbord accepts.
#
#   CATALOG_URL     where the catalog is published (default: https://atiannicelli.github.io/snug-harbor/catalog/v1/)
#   CATALOG_PUBKEY  public key to verify with (default: catalog/snug-harbor-catalog.pub)
#
# Usage: fetch-catalog.sh <out>
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
out="${1:?usage: fetch-catalog.sh <out>}"
url="${CATALOG_URL:-https://atiannicelli.github.io/snug-harbor/catalog/v1/}"
url="${url%/}/"
harbord_dir="${HARBORD_DIR:-$root/harbord}"

fail() { echo "fetch-catalog: $*" >&2; exit 1; }

[[ "${HARBOR_RELEASE:-}" == 1 ]] && fail "releases sign the catalog from the tree; set CATALOG_KEY_FILE"

rm -rf "$out"
mkdir -p "$out"
out="$(cd "$out" && pwd)"

get() { curl -fsSL --retry 3 --connect-timeout 15 -o "$out/$1" "$url$1"; }
for f in catalog.json catalog.json.minisig; do
    get "$f" || fail "couldn't download $url$f (build offline with DEV_CATALOG=1)"
done
if ! { get regions.json && get regions.json.minisig; }; then
    echo "fetch-catalog: warning: no published regions.json; the region picker waits for harbord's first sync" >&2
    rm -f "$out/regions.json" "$out/regions.json.minisig"
fi

pub="$("$here/catalog-pubkey.sh")"
[[ -n "$pub" ]] || fail "no catalog public key; set CATALOG_PUBKEY"
if [[ -f "$harbord_dir/go.mod" ]]; then
    (cd "$harbord_dir" && CGO_ENABLED=1 go run -tags=sqlite_fts5 ./cmd/harbord catalog verify --dir "$out" \
        --pubkey "$pub" >/dev/null) || fail "the catalog at $url isn't signed by $pub"
    echo "fetch-catalog: bundled the published catalog from $url (signature verified)"
else
    echo "fetch-catalog: warning: harbord not found; bundled $url without checking its signature" >&2
fi
