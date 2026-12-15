# Snug Harbor

**Your internet, stocked for when it's gone.**

Snug Harbor is a free, open-source macOS app that turns an always-on Apple-silicon Mac into an offline knowledge server.
Pick what matters, such as Wikipedia, medical references, survival manuals, repair guides, textbooks, maps of your
region and a local AI assistant. Snug Harbor shows how much storage your selection needs before it downloads anything,
stocks it straight from each publisher and restocks it on your schedule so it doesn't go stale.

If the internet goes down, Snug Harbor shares everything on your local network. Turn sharing on yourself, or let Snug Harbor turn
it on when it detects an outage on your home network. Every phone, tablet and laptop on your Wi-Fi can then open `http://harbor.local` to
search the library, read maps, find the nearest pharmacy or shelter, or ask the AI. None of it needs the internet once
stocking has finished.

> **Status: pre-alpha.** There's no signed or notarized release yet, but you can [build Snug Harbor from
> source](#build-from-source).

## How it works

1. **Choose** a starter kit sized to your drive (128 GB, 512 GB, 2 TB or 8 TB), or pick items from the catalog.
2. **Pre-flight**: see the storage each item, category and drive needs, including the peak while an item is being
   replaced, a safety reserve, the download size and an estimated time. Snug Harbor won't start a plan that doesn't fit
   unless you override it.
3. **Stock**: resumable, verified downloads straight from each publisher.
4. **Snug Harbor**: each item has its own schedule. A new version replaces the old one only after it's verified, and a
   failed restock leaves the working copy live.
5. **Share**: one switch makes everything available on your local network.

Snug Harbor runs as native macOS processes, with no Docker. A Go daemon (`harbord`) does the work, a menu-bar app manages
it on the Mac, and a web portal serves everyone on the network.

## What it can stock

The catalog includes Wikipedia, Wiktionary, Wikivoyage and Wikisource; MDWiki, MedlinePlus and military medicine;
Survivor Library, US Army publications, Ready.gov and Appropedia; iFixit and Stack Exchange repair and how-to sites;
Khan Academy, PhET, LibreTexts and OpenStax; Project Gutenberg; offline maps and place search from [Overture
Maps](https://overturemaps.org/); and Ollama models such as Qwen3, Llama 3.2 and gpt-oss. Later phases add Kolibri,
DailyMed, USDA FoodData Central, Standard Ebooks, Meshtastic firmware, Argos Translate, terrain and more. See the
[catalog](docs/catalog.md).

## Documentation

| Document | What's in it |
|---|---|
| [Product](docs/product.md) | The pitch, who it's for, the core loop, starter kits, phases and non-goals |
| [Architecture](docs/architecture.md) | Components, the restock pipeline, storage pre-flight, maps, AI, networking, recovery and security |
| [Catalog](docs/catalog.md) | How catalog items are described, validated, signed and added, and the seed catalog |
| [Server setup](docs/server-setup.md) | Preparing a dedicated Mac to run unattended and recover from power cuts |
| [Admin API](api/admin.openapi.yaml) | OpenAPI contract between `harbord` and the menu-bar app (Unix socket) |
| [Portal API](api/portal.openapi.yaml) | OpenAPI contract between `harbord` and the LAN web portal |
| [API conventions](api/README.md) | What the two contracts share, and how to lint, bundle and generate code from them |

## Repository layout

| Path | What it is |
|---|---|
| [`harbord/`](harbord/README.md) | The Go daemon: pre-flight, the restock pipeline, the services and the LAN gateway |
| [`portal/`](portal/README.md) | The Preact web portal people on the network open, embedded in harbord |
| [`app/`](app/README.md) | The SwiftUI menu-bar app, the root helper and a mock admin API |
| [`packaging/`](packaging/README.md) | Bundling, signing, the DMG, Sparkle, Homebrew and the signed catalog on GitHub Pages |
| [`api/`](api/README.md) | OpenAPI contracts for the admin and portal APIs |
| [`catalog/`](docs/catalog.md) | The content catalog: schemas, `items/*.yaml`, `kits/*.yaml`, `regions.json` and the catalog public key |
| [`docs/`](#documentation) | Product, architecture, catalog and server-setup documents |
| `scripts/` | `validate_catalog.py` and `generate_notices.py` |
| [`Makefile`](Makefile) | Builds everything into a DMG; see [packaging/README.md](packaging/README.md) |
| [`THIRD_PARTY_NOTICES.txt`](THIRD_PARTY_NOTICES.txt) | Licences of the software Snug Harbor ships |
| `.github/workflows/` | CI for each part, the release, the regions build and the notices check |
| [`CONTRIBUTING.md`](CONTRIBUTING.md), [`SECURITY.md`](SECURITY.md) | How to contribute and how to report vulnerabilities |

## Build from source

You need an Apple-silicon Mac with macOS 26 and Xcode 26 or later, plus [Go](https://go.dev/) (the version in
`harbord/go.mod`), Node 24 and [uv](https://docs.astral.sh/uv/). Then run:

```sh
make
```

It builds the portal, harbord, the app and the helper, and writes an ad-hoc signed `build/SnugHarbor-<version>.dmg` that
runs only on the Mac that built it. The build downloads the published signed catalog to bundle in the app. To skip
that download, for example when you're offline, run `make DEV_CATALOG=1`. It signs the tree's `catalog/` with a
throwaway key instead, so that build won't accept catalog updates. [packaging/README.md](packaging/README.md) covers the other targets, the build
variables and releasing.

## Requirements

- A Mac with Apple silicon running macOS 26 or later, ideally one that can stay on all the time
- Enough storage for what you choose: from about 60 GB for the smallest starter kit to several terabytes
- 16 GB of memory or more for the AI assistant

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) for how to build and test, how to propose a catalog
item and how to sign off your commits. The catalog is the easiest place to start: each source is one YAML file in
`catalog/items/`, checked with `uv run scripts/validate_catalog.py`. Everyone taking part follows the
[code of conduct](CODE_OF_CONDUCT.md).

## Security

Please report vulnerabilities privately, as [SECURITY.md](SECURITY.md) describes, not in a public issue.

## Licence

Snug Harbor is licensed under the [Apache License 2.0](LICENSE). The content it stocks is not part of Snug Harbor. Each item
carries its own licence and attribution, listed in the catalog and on the portal's Sources page.
