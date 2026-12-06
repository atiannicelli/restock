#!/bin/bash
# Builds catalog/items/*.yaml and catalog/kits.yaml into <out>/catalog.json and signs it with minisign, using
# restockd's own builder so the format and signature match what restockd verifies.
#
#   CATALOG_KEY_FILE   minisign secret key (unsigned if unset)
#   MINISIGN_PASSWORD  password for the key (empty for the dev key)
#   CATALOG_PUBKEY     public key to verify the result with (default: the .pub next to the key, else
#                      catalog/restock-catalog.pub)
#   CATALOG_REGIONS    regions.json to sign and ship alongside (default: the committed catalog/regions.json)
#   RESTOCK_RELEASE=1  fail instead of falling back to an unsigned catalog
#
# Usage: build-catalog.sh <out>
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
out="${1:?usage: build-catalog.sh <out>}"
restockd_dir="${RESTOCKD_DIR:-$root/restockd}"
key="${CATALOG_KEY_FILE:-}"
commit="$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)"

fail() { echo "build-catalog: $*" >&2; exit 1; }

rm -rf "$out"
mkdir -p "$out"
out="$(cd "$out" && pwd)"

if [[ ! -f "$restockd_dir/go.mod" ]]; then
    [[ "${RESTOCK_RELEASE:-}" == 1 ]] && fail "$restockd_dir/go.mod not found; releases need restockd to sign the catalog"
    echo "build-catalog: restockd not found; writing an unsigned catalog with packaging/catalog/build_catalog.py" >&2
    uv run --quiet --script "$root/packaging/catalog/build_catalog.py" --out "$out"
    exit 0
fi

args=(catalog build --src "$root/catalog" --out "$out" --commit "$commit")
if [[ -n "$key" ]]; then
    [[ -f "$key" ]] || fail "CATALOG_KEY_FILE $key not found"
    args+=(--key "$(cd "$(dirname "$key")" && pwd)/$(basename "$key")")
elif [[ "${RESTOCK_RELEASE:-}" == 1 ]]; then
    fail "CATALOG_KEY_FILE is required for a release"
fi
if [[ -z "${CATALOG_REGIONS+set}" && -f "$root/catalog/regions.json" ]]; then
    CATALOG_REGIONS="$root/catalog/regions.json"
fi
if [[ -n "${CATALOG_REGIONS:-}" ]]; then
    args+=(--regions "$(cd "$(dirname "$CATALOG_REGIONS")" && pwd)/$(basename "$CATALOG_REGIONS")")
fi
(cd "$restockd_dir" && CGO_ENABLED=1 go run -tags=sqlite_fts5 ./cmd/restockd "${args[@]}")

if [[ -n "$key" ]]; then
    pub="$("$root/packaging/scripts/catalog-pubkey.sh")"
    [[ -n "$pub" ]] || fail "set CATALOG_PUBKEY to verify the signature"
    (cd "$restockd_dir" && CGO_ENABLED=1 go run -tags=sqlite_fts5 ./cmd/restockd catalog verify --dir "$out" \
        --pubkey "$pub" >/dev/null) || fail "$key doesn't match the public key $pub"
    echo "build-catalog: signature verified"
fi
