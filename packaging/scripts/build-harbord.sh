#!/bin/bash
# Builds harbord with the portal embedded and the catalog public key baked in, using harbord's Makefile.
# Skips (or fails, with HARBOR_RELEASE=1) when harbord/ isn't there yet.
#
#   CATALOG_PUBKEY  minisign public key (the bare RW... line) harbord trusts for catalog.json
#                   (default: the .pub next to CATALOG_KEY_FILE, else catalog/snug-harbor-catalog.pub)
#   VERSION         version string for harbord
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
harbord_dir="${HARBORD_DIR:-$root/harbord}"
portal_dist="${PORTAL_DIST:-$root/portal/dist}"

if [[ ! -f "$harbord_dir/Makefile" ]]; then
    [[ "${HARBOR_RELEASE:-}" == 1 ]] && { echo "build-harbord: $harbord_dir/Makefile not found" >&2; exit 1; }
    echo "build-harbord: $harbord_dir/Makefile not found; the app will be bundled without harbord" >&2
    exit 0
fi

pub="$("$root/packaging/scripts/catalog-pubkey.sh")"
if [[ -z "$pub" ]]; then
    [[ "${HARBOR_RELEASE:-}" == 1 ]] && { echo "build-harbord: CATALOG_PUBKEY is required for a release" >&2; exit 1; }
    echo "build-harbord: no CATALOG_PUBKEY; harbord will only use a local catalog" >&2
fi

if [[ -f "$portal_dist/index.html" ]]; then
    make -C "$harbord_dir" portal PORTAL_DIST="$portal_dist"
else
    [[ "${HARBOR_RELEASE:-}" == 1 ]] && { echo "build-harbord: $portal_dist/index.html not found" >&2; exit 1; }
    echo "build-harbord: $portal_dist/index.html not found; using harbord's embedded placeholder" >&2
fi
make -C "$harbord_dir" build VERSION="${VERSION:-0.1.0}" CATALOG_PUBKEY="$pub"

# A -X flag for a variable that no longer exists is ignored without a word, which would ship a harbord that trusts no
# catalog key. Ask the binary which key it will use. (grep is no good here: Go records the -ldflags text in the binary.)
if [[ -n "$pub" && "$("$harbord_dir/bin/harbord" version --manifest-key)" != "$pub" ]]; then
    echo "build-harbord: $harbord_dir/bin/harbord does not carry the public key; check the -X flag in harbord/Makefile" >&2
    exit 1
fi
