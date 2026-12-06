#!/bin/bash
# Bundles api/admin.openapi.yaml and prepares it for swift-openapi-generator.
# Run after changing the admin contract; CI fails if the checked-in copy is stale.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
out="$root/app/Sources/RestockAPI/openapi.yaml"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

(cd "$root" && npx --yes @redocly/cli@2 bundle api/admin.openapi.yaml --output "$tmp/admin.openapi.yaml" >/dev/null)
uv run --quiet --script "$root/app/Scripts/prepare-openapi.py" "$tmp/admin.openapi.yaml" "$out"
echo "Wrote ${out#"$root"/}"
