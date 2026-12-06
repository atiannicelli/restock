#!/bin/bash
# Prints a file from the gh-pages branch, or nothing if the branch or file doesn't exist yet.
# Usage: fetch-pages-file.sh <path on gh-pages>
set -euo pipefail
path="${1:?usage: fetch-pages-file.sh <path>}"
git fetch --quiet origin gh-pages 2>/dev/null || exit 0
git show "FETCH_HEAD:$path" 2>/dev/null || true
