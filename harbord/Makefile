GO ?= go
GOFLAGS := -tags=sqlite_fts5
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)
# The key the published catalog is signed with; override it to trust another key, e.g. a throwaway one.
CATALOG_PUBKEY ?= $(shell tail -n 1 $(CURDIR)/../catalog/snug-harbor-catalog.pub 2>/dev/null)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null)
LDFLAGS := -X github.com/atiannicelli/snug-harbor/harbord/internal/config.Version=$(VERSION) \
	-X github.com/atiannicelli/snug-harbor/harbord/internal/config.Commit=$(COMMIT) \
	-X github.com/atiannicelli/snug-harbor/harbord/internal/config.CatalogPublicKey=$(CATALOG_PUBKEY)
PORTAL_DIST := ../portal/dist
WEB_DIST := internal/web/dist

REGIONS_FLAGS ?=

.PHONY: all build portal test vet dev catalog regions clean

all: build

build:
	CGO_ENABLED=1 $(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o bin/harbord ./cmd/harbord

# Copy the built portal into the embed directory. Run "npm run build" in ../portal first.
portal:
	@test -f $(PORTAL_DIST)/index.html || (echo "$(PORTAL_DIST)/index.html not found: build the portal first" && exit 1)
	find $(WEB_DIST) -mindepth 1 -delete
	cp -R $(PORTAL_DIST)/. $(WEB_DIST)/

test:
	CGO_ENABLED=1 $(GO) test $(GOFLAGS) ./...

vet:
	$(GO) vet $(GOFLAGS) ./...

# Run the daemon as the current user with a temporary stockpile and the repository catalog.
dev: build
	./bin/harbord --dev --local-catalog ../catalog

catalog:
	$(GO) run $(GOFLAGS) ./cmd/harbord catalog build --src ../catalog --out bin/catalog

# Rebuild ../catalog/regions.json from the latest Overture divisions. REGIONS_FLAGS=--geometry=false skips the
# polygons, which reads a few hundred MB instead of every division_area geometry.
regions:
	CGO_ENABLED=1 $(GO) run $(GOFLAGS) ./cmd/harbord catalog regions --out ../catalog/regions.json $(REGIONS_FLAGS)

clean:
	rm -rf bin
