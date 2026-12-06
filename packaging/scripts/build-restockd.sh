#!/bin/bash
# Builds restockd with the portal embedded and the catalog public key baked in, using restockd's Makefile.
# Skips (or fails, with RESTOCK_RELEASE=1) when restockd/ isn't there yet.
#
#   CATALOG_PUBKEY  minisign public key (the bare RW... line) restockd trusts for catalog.json
#                   (default: the .pub next to CATALOG_KEY_FILE)
#   VERSION         version string for restockd
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
restockd_dir="${RESTOCKD_DIR:-$root/restockd}"
portal_dist="${PORTAL_DIST:-$root/portal/dist}"

if [[ ! -f "$restockd_dir/Makefile" ]]; then
    [[ "${RESTOCK_RELEASE:-}" == 1 ]] && { echo "build-restockd: $restockd_dir/Makefile not found" >&2; exit 1; }
    echo "build-restockd: $restockd_dir/Makefile not found; the app will be bundled without restockd" >&2
    exit 0
fi

pub="${CATALOG_PUBKEY:-}"
key="${CATALOG_KEY_FILE:-}"
[[ -z "$pub" && -n "$key" && -f "${key%.key}.pub" ]] && pub="$(tail -n 1 "${key%.key}.pub")"
if [[ -z "$pub" ]]; then
    [[ "${RESTOCK_RELEASE:-}" == 1 ]] && { echo "build-restockd: CATALOG_PUBKEY is required for a release" >&2; exit 1; }
    echo "build-restockd: no CATALOG_PUBKEY; restockd will only use a local catalog" >&2
fi

if [[ -f "$portal_dist/index.html" ]]; then
    make -C "$restockd_dir" portal PORTAL_DIST="$portal_dist"
else
    [[ "${RESTOCK_RELEASE:-}" == 1 ]] && { echo "build-restockd: $portal_dist/index.html not found" >&2; exit 1; }
    echo "build-restockd: $portal_dist/index.html not found; using restockd's embedded placeholder" >&2
fi
make -C "$restockd_dir" build VERSION="${VERSION:-0.1.0}" CATALOG_PUBKEY="$pub"
