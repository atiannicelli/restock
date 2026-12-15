# Builds Snug Harbor in dependency order: the LAN portal, harbord with the portal embedded, the signed catalog, the
# menu-bar app, then SnugHarbor.app and its DMG.
#
#   make             build/SnugHarbor-<version>.dmg, ad-hoc signed (runs on this Mac only)
#   make test        app tests, and harbord's when it's present
#   make mock        run the app against the mock admin API
#   make snapshots   render the main screens against the mock into build/snapshots
#   make release     Developer ID signed, notarized and stapled app and DMG (see packaging/README.md)
#
# Steps for parts that aren't in the tree yet (portal/, harbord/) are skipped with a warning, except in a release.

SHELL := /bin/bash
.DEFAULT_GOAL := dmg

BUILD := $(CURDIR)/build
HARBORD_DIR ?= $(CURDIR)/harbord
PORTAL_DIR ?= $(CURDIR)/portal
VERSION_INFO := $(shell packaging/scripts/version.sh)
VERSION ?= $(word 1,$(VERSION_INFO))
BUILD_NUMBER ?= $(word 2,$(VERSION_INFO))
CODESIGN_IDENTITY ?= -
APP := $(BUILD)/SnugHarbor.app
DMG := $(BUILD)/SnugHarbor-$(VERSION).dmg

# harbord trusts the real catalog key in catalog/snug-harbor-catalog.pub. Without the private key (CATALOG_KEY_FILE), a
# build bundles the published catalog, which that key verifies. DEV_CATALOG=1 instead signs the tree's catalog/ with a
# throwaway key and builds that key into harbord, for offline builds or trying catalog edits; such a build won't
# accept the published catalog.
CATALOG_URL ?= https://atiannicelli.github.io/snug-harbor/catalog/v1/
ifeq ($(strip $(CATALOG_KEY_FILE)),)
ifeq ($(DEV_CATALOG),1)
CATALOG_KEY_FILE := $(BUILD)/keys/dev-catalog.key
DEV_CATALOG_KEY := 1
export MINISIGN_PASSWORD :=
else
FETCH_CATALOG := 1
endif
endif

export VERSION BUILD_NUMBER CODESIGN_IDENTITY CATALOG_KEY_FILE CATALOG_URL HARBORD_DIR
export PORTAL_DIST := $(PORTAL_DIR)/dist

.PHONY: all portal harbord catalog-key catalog app bundle sign dmg check-release release notarize test snapshots \
	mock clean

all: dmg

portal:
	@if [[ ! -f "$(PORTAL_DIR)/package.json" ]]; then \
		echo "portal: $(PORTAL_DIR)/package.json not found; skipping"; \
	elif ! command -v npm >/dev/null && [[ "$$HARBOR_RELEASE" != 1 ]]; then \
		echo "portal: npm not found; skipping"; \
	else \
		cd "$(PORTAL_DIR)" && npm ci --no-audit --no-fund && npm run build; \
	fi

catalog-key:
ifeq ($(DEV_CATALOG_KEY),1)
	@[[ "$$HARBOR_RELEASE" != 1 ]] || { echo "catalog-key: set CATALOG_KEY_FILE for a release" >&2; exit 1; }
	@packaging/scripts/dev-catalog-key.sh $(BUILD)/keys
endif

harbord: portal catalog-key
	packaging/scripts/build-harbord.sh

catalog: catalog-key
ifeq ($(FETCH_CATALOG),1)
	packaging/scripts/fetch-catalog.sh $(BUILD)/catalog
else
	packaging/scripts/build-catalog.sh $(BUILD)/catalog
endif

app:
	cd app && swift build -c release --arch arm64 --product SnugHarbor
	cd app && swift build -c release --arch arm64 --product harbor-helper

bundle: harbord catalog app
	HARBORD_BIN="$(HARBORD_DIR)/bin/harbord" CATALOG_DIR="$(BUILD)/catalog" packaging/scripts/build-app.sh $(BUILD)

sign: bundle
	packaging/scripts/sign.sh $(APP)

dmg: sign
	packaging/scripts/make-dmg.sh $(APP) $(DMG)

check-release:
	@[[ "$$HARBOR_RELEASE" == 1 ]] || { echo "release: run as HARBOR_RELEASE=1 make release" >&2; exit 1; }
	@[[ "$(CODESIGN_IDENTITY)" != - ]] || { echo "release: set CODESIGN_IDENTITY to a Developer ID" >&2; exit 1; }

# The app is notarized and stapled on its own first so it passes Gatekeeper offline once copied out of the DMG.
release: check-release sign
	packaging/scripts/notarize.sh $(APP)
	packaging/scripts/make-dmg.sh $(APP) $(DMG)
	packaging/scripts/notarize.sh $(DMG)

notarize:
	packaging/scripts/notarize.sh $(DMG)

test:
	cd app && swift test
	@if [[ -f "$(HARBORD_DIR)/Makefile" ]]; then $(MAKE) -C "$(HARBORD_DIR)" test; fi

snapshots:
	cd app && swift build --product harbor-snapshots && "$$(swift build --show-bin-path)/harbor-snapshots" \
		$(BUILD)/snapshots

MOCK_ARGS ?= --speed 20
mock:
	cd app && swift build --product harbor-mock && swift build --product SnugHarbor
	cd app && bin="$$(swift build --show-bin-path)" && sock="$$(mktemp -d)/admin.sock" && \
		{ "$$bin/harbor-mock" --socket "$$sock" $(MOCK_ARGS) & pid=$$!; trap 'kill $$pid' EXIT; sleep 1; \
		HARBOR_ADMIN_SOCKET="$$sock" "$$bin/SnugHarbor"; }

clean:
	rm -rf $(BUILD)
	cd app && swift package clean
	@if [[ -f "$(HARBORD_DIR)/Makefile" ]]; then $(MAKE) -C "$(HARBORD_DIR)" clean; fi
