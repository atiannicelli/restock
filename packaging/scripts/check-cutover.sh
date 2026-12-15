#!/bin/bash
# Read-only checks to run right after the repository is renamed (and again after the first release). It changes
# nothing; it prints PASS, FAIL or INFO for each thing and exits non-zero if anything FAILed.
#
#   OWNER    GitHub owner                (default: atiannicelli)
#   NEW      the new repository name     (default: snug-harbor)
#   OLD      the old repository name     (default: restock)
#
# Usage: check-cutover.sh
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
owner="${OWNER:-atiannicelli}"
new="${NEW:-snug-harbor}"
old="${OLD:-restock}"
failed=0

pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; failed=1; }
info() { echo "INFO  $*"; }
code() { curl -sS -o /dev/null -w '%{http_code}' --connect-timeout 15 "$1" 2>/dev/null || echo 000; }

# 1. The repository has its new name.
if [[ "$(gh api "repos/$owner/$new" --jq .name 2>/dev/null)" == "$new" ]]; then
    pass "github.com/$owner/$new exists"
else
    fail "github.com/$owner/$new does not exist (has the repository been renamed?)"
fi
if git -C "$here" remote get-url origin 2>/dev/null | grep -q "/$old\(\.git\)\?$"; then
    info "this checkout's origin still says $old; run: git remote set-url origin git@github.com:$owner/$new.git"
fi

# 2. The signed catalog is published at the new address and the build's key verifies it.
site="https://$owner.github.io/$new"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
if CATALOG_URL="$site/catalog/v1/" "$here/fetch-catalog.sh" "$tmp/catalog" >"$tmp/log" 2>&1; then
    pass "$site/catalog/v1/ is published and signed by the key this build trusts"
else
    fail "$site/catalog/v1/: $(tail -n 1 "$tmp/log")"
fi

# 3. The old address. After the rename GitHub Pages stops serving it; nothing is mirrored, because the only install
# (the mini) has its saved URL rewritten by 'harbord migrate'.
case "$(code "https://$owner.github.io/$old/catalog/v1/catalog.json")" in
    200) info "the old Pages address still answers (the repository may not be renamed yet)" ;;
    404) info "the old Pages address is gone, as expected; any install still pointing at it falls back to its bundled catalog" ;;
    *) info "the old Pages address gave an unexpected answer" ;;
esac

# 4. The update feed. It exists once the first release has been published.
case "$(code "$site/appcast.xml")" in
    200) pass "$site/appcast.xml is published" ;;
    *) info "no appcast yet; the release job publishes it with the first release" ;;
esac

# 5. The Homebrew tap the release job pushes the cask to.
if gh api "repos/$owner/homebrew-$new" --silent 2>/dev/null; then
    pass "the tap $owner/homebrew-$new exists"
else
    info "the tap $owner/homebrew-$new does not exist yet; create it before the first release (the release job pushes to it)"
fi

# 6. The names the release workflows read. Only the names are checked, never the values.
for s in CATALOG_MINISIGN_KEY CATALOG_MINISIGN_PASSWORD; do
    if gh secret list --repo "$owner/$new" 2>/dev/null | cut -f1 | grep -qx "$s"; then
        pass "secret $s is set"
    else
        info "secret $s is not visible to this login (it may still be set); the release and catalog jobs need it"
    fi
done
if gh variable list --repo "$owner/$new" 2>/dev/null | cut -f1 | grep -qx CATALOG_PUBKEY; then
    pass "variable CATALOG_PUBKEY is set"
else
    info "variable CATALOG_PUBKEY is not visible to this login; the release job needs it"
fi

exit $failed
