#!/bin/bash
# Renders the cask for a release DMG: render-cask.sh <version> <SnugHarbor-<version>.dmg> > snug-harbor.rb
set -euo pipefail
version="${1:?usage: render-cask.sh <version> <dmg>}"
dmg="${2:?usage: render-cask.sh <version> <dmg>}"
sha="$(shasum -a 256 "$dmg" | cut -d' ' -f1)"
sed -e "s/@VERSION@/$version/" -e "s/@SHA256@/$sha/" "$(dirname "$0")/snug-harbor.rb.template"
