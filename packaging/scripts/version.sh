#!/bin/bash
# Prints "<marketing version> <build number>".
# The marketing version comes from VERSION, else a vX.Y.Z tag on HEAD, else 0.1.0.
# The build number (CFBundleVersion, which Sparkle compares) is the commit count, so it only grows on main.
set -euo pipefail
cd "$(dirname "$0")/../.."

version="${VERSION:-}"
if [[ -z "$version" ]]; then
    tag="$(git describe --tags --exact-match --match 'v[0-9]*' 2>/dev/null || true)"
    version="${tag#v}"
fi
version="${version:-0.1.0}"
build="${BUILD_NUMBER:-$(git rev-list --count HEAD 2>/dev/null || echo 1)}"
echo "$version $build"
