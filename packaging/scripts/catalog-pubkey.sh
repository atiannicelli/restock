#!/bin/bash
# Prints the catalog public key (the bare RW... line) a build trusts: CATALOG_PUBKEY, else the .pub next to
# CATALOG_KEY_FILE, else the real key committed in catalog/snug-harbor-catalog.pub. Prints nothing if there's none.
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
key="${CATALOG_KEY_FILE:-}"

if [[ -n "${CATALOG_PUBKEY:-}" ]]; then
    echo "$CATALOG_PUBKEY"
elif [[ -n "$key" && -f "${key%.key}.pub" ]]; then
    tail -n 1 "${key%.key}.pub"
elif [[ -f "$root/catalog/snug-harbor-catalog.pub" ]]; then
    tail -n 1 "$root/catalog/snug-harbor-catalog.pub"
fi
