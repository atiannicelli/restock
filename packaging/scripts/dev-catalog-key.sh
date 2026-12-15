#!/bin/bash
# Makes a throwaway minisign key for DEV_CATALOG=1 builds, so the tree's catalog/ is signed and harbord trusts it.
# Other builds trust the real key in catalog/snug-harbor-catalog.pub; a DEV_CATALOG build won't accept the published
# catalog.
# Usage: dev-catalog-key.sh <dir>   (writes <dir>/dev-catalog.key and .pub, encrypted with an empty password)
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
dir="${1:?usage: dev-catalog-key.sh <dir>}"
harbord_dir="${HARBORD_DIR:-$root/harbord}"

[[ -f "$dir/dev-catalog.key" && -f "$dir/dev-catalog.pub" ]] && exit 0
if [[ ! -f "$harbord_dir/go.mod" ]]; then
    echo "dev-catalog-key: $harbord_dir/go.mod not found; skipping (the bundled catalog will be unsigned)" >&2
    exit 0
fi
mkdir -p "$dir"
dir="$(cd "$dir" && pwd)"
(cd "$harbord_dir" && MINISIGN_PASSWORD='' CGO_ENABLED=1 go run -tags=sqlite_fts5 ./cmd/harbord catalog keygen --out "$dir/dev-catalog" >/dev/null)
echo "dev-catalog-key: wrote $dir/dev-catalog.key (local builds only)"
