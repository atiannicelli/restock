# Builds Restock in dependency order: the LAN portal, restockd with the portal embedded, the signed catalog, the
# menu-bar app, then Restock.app and its DMG.
#
#   make             build/Restock-<version>.dmg, ad-hoc signed (runs on this Mac only)
#   make test        app tests, and restockd's when it's present
#   make mock        run the app against the mock admin API
#   make snapshots   render the main screens against the mock into build/snapshots
#   make release     Developer ID signed, notarized and stapled app and DMG (see packaging/README.md)
#
# Steps for parts that aren't in the tree yet (portal/, restockd/) are skipped with a warning, except in a release.

SHELL := /bin/bash
.DEFAULT_GOAL := dmg

BUILD := $(CURDIR)/build
RESTOCKD_DIR ?= $(CURDIR)/restockd
PORTAL_DIR ?= $(CURDIR)/portal
VERSION_INFO := $(shell packaging/scripts/version.sh)
VERSION ?= $(word 1,$(VERSION_INFO))
BUILD_NUMBER ?= $(word 2,$(VERSION_INFO))
CODESIGN_IDENTITY ?= -
APP := $(BUILD)/Restock.app
DMG := $(BUILD)/Restock-$(VERSION).dmg

# restockd trusts the real catalog key in catalog/restock-catalog.pub. Without the private key (CATALOG_KEY_FILE), a
# build bundles the published catalog, which that key verifies. DEV_CATALOG=1 instead signs the tree's catalog/ with a
# throwaway key and builds that key into restockd, for offline builds or trying catalog edits; such a build won't
# accept the published catalog.
CATALOG_URL ?= https://atiannicelli.github.io/restock/catalog/v1/
ifeq ($(strip $(CATALOG_KEY_FILE)),)
ifeq ($(DEV_CATALOG),1)
CATALOG_KEY_FILE := $(BUILD)/keys/dev-catalog.key
DEV_CATALOG_KEY := 1
export MINISIGN_PASSWORD :=
else
FETCH_CATALOG := 1
endif
endif

export VERSION BUILD_NUMBER CODESIGN_IDENTITY CATALOG_KEY_FILE CATALOG_URL RESTOCKD_DIR
export PORTAL_DIST := $(PORTAL_DIR)/dist

.PHONY: all portal restockd catalog-key catalog app bundle sign dmg check-release release notarize test snapshots \
	mock clean

all: dmg

portal:
	@if [[ ! -f "$(PORTAL_DIR)/package.json" ]]; then \
		echo "portal: $(PORTAL_DIR)/package.json not found; skipping"; \
	elif ! command -v npm >/dev/null && [[ "$$RESTOCK_RELEASE" != 1 ]]; then \
		echo "portal: npm not found; skipping"; \
	else \
		cd "$(PORTAL_DIR)" && npm ci --no-audit --no-fund && npm run build; \
	fi

catalog-key:
ifeq ($(DEV_CATALOG_KEY),1)
	@[[ "$$RESTOCK_RELEASE" != 1 ]] || { echo "catalog-key: set CATALOG_KEY_FILE for a release" >&2; exit 1; }
	@packaging/scripts/dev-catalog-key.sh $(BUILD)/keys
endif

restockd: portal catalog-key
	packaging/scripts/build-restockd.sh

catalog: catalog-key
ifeq ($(FETCH_CATALOG),1)
	packaging/scripts/fetch-catalog.sh $(BUILD)/catalog
else
	packaging/scripts/build-catalog.sh $(BUILD)/catalog
endif

app:
	cd app && swift build -c release --arch arm64 --product Restock
	cd app && swift build -c release --arch arm64 --product restock-helper

bundle: restockd catalog app
	RESTOCKD_BIN="$(RESTOCKD_DIR)/bin/restockd" CATALOG_DIR="$(BUILD)/catalog" packaging/scripts/build-app.sh $(BUILD)

sign: bundle
	packaging/scripts/sign.sh $(APP)

dmg: sign
	packaging/scripts/make-dmg.sh $(APP) $(DMG)

check-release:
	@[[ "$$RESTOCK_RELEASE" == 1 ]] || { echo "release: run as RESTOCK_RELEASE=1 make release" >&2; exit 1; }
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
	@if [[ -f "$(RESTOCKD_DIR)/Makefile" ]]; then $(MAKE) -C "$(RESTOCKD_DIR)" test; fi

snapshots:
	cd app && swift build --product restock-snapshots && "$$(swift build --show-bin-path)/restock-snapshots" \
		$(BUILD)/snapshots

MOCK_ARGS ?= --speed 20
mock:
	cd app && swift build --product restock-mock && swift build --product Restock
	cd app && bin="$$(swift build --show-bin-path)" && sock="$$(mktemp -d)/admin.sock" && \
		{ "$$bin/restock-mock" --socket "$$sock" $(MOCK_ARGS) & pid=$$!; trap 'kill $$pid' EXIT; sleep 1; \
		RESTOCK_ADMIN_SOCKET="$$sock" "$$bin/Restock"; }

clean:
	rm -rf $(BUILD)
	cd app && swift package clean
	@if [[ -f "$(RESTOCKD_DIR)/Makefile" ]]; then $(MAKE) -C "$(RESTOCKD_DIR)" clean; fi
