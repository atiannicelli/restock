#!/bin/bash
# Copies files into a directory of the gh-pages branch and pushes it, leaving everything else on the branch alone, so
# the catalog job and the app release job can each update their part of the site:
#
#   catalog/v1/catalog.json(.minisig), regions.json(.minisig)   catalog job
#   appcast.xml                                                 release job
#
# If the other job pushed first, the copy is redone on top of its commit. Run from a checkout whose "origin" can be
# pushed to (actions/checkout's token with contents: write).
# Usage: publish-pages.sh <source dir> <dest dir on gh-pages> <commit message>
set -euo pipefail
src="$(cd "${1:?usage: publish-pages.sh <src> <dest> <message>}" && pwd)"
dest="${2:?usage: publish-pages.sh <src> <dest> <message>}"
message="${3:?usage: publish-pages.sh <src> <dest> <message>}"
root="$(git rev-parse --show-toplevel)"
tree="$(mktemp -d)/pages"

cleanup() { git -C "$root" worktree remove --force "$tree" 2>/dev/null || true; }
trap cleanup EXIT

for attempt in 1 2 3 4 5; do
    cleanup
    if git -C "$root" fetch --quiet origin gh-pages 2>/dev/null; then
        git -C "$root" worktree add --quiet --detach "$tree" FETCH_HEAD
    else
        git -C "$root" worktree add --quiet --detach "$tree"
        git -C "$tree" checkout --quiet --orphan gh-pages
        git -C "$tree" rm -rf --quiet --ignore-unmatch .
    fi

    mkdir -p "$tree/$dest"
    cp -R "$src/." "$tree/$dest/"
    touch "$tree/.nojekyll"
    git -C "$tree" add -A
    if git -C "$tree" diff --cached --quiet; then
        echo "publish-pages: nothing changed"
        exit 0
    fi
    git -C "$tree" -c user.name="github-actions[bot]" \
        -c user.email="41898282+github-actions[bot]@users.noreply.github.com" commit --quiet -m "$message"
    if git -C "$tree" push --quiet origin HEAD:refs/heads/gh-pages; then
        echo "publish-pages: pushed $dest to gh-pages"
        exit 0
    fi
    echo "publish-pages: push rejected (attempt $attempt); retrying on the latest gh-pages" >&2
    sleep $((attempt * 3))
done
echo "publish-pages: giving up" >&2
exit 1
