# Restock

**Your internet, stocked for when it's gone.**

Restock is a free, open-source macOS app that turns an always-on Apple-silicon Mac into an offline knowledge server.
Pick what matters, such as Wikipedia, medical references, survival manuals, repair guides, textbooks, maps of your
region and a local AI assistant. Restock shows how much storage your selection needs before it downloads anything,
stocks it straight from each publisher and restocks it on your schedule so it doesn't go stale.

If the internet goes down, Restock shares everything on your local network. Turn sharing on yourself, or let Restock turn
it on when it detects an outage. Every phone, tablet and laptop on your Wi-Fi can then open `http://restock.local` to
search the library, read maps, find the nearest pharmacy or shelter, or ask the AI. None of it needs the internet once
stocking has finished.

> **Status: pre-alpha, design phase.** This repository holds the product description, architecture, content catalog
> and API contracts. There is no app to install yet.

## How it works

1. **Choose** a starter kit sized to your drive (128 GB, 512 GB, 2 TB or 8 TB), or pick items from the catalog.
2. **Pre-flight**: see the storage each item, category and drive needs, including the peak while an item is being
   replaced, a safety reserve, the download size and an estimated time. Restock won't start a plan that doesn't fit
   unless you override it.
3. **Stock**: resumable, verified downloads straight from each publisher.
4. **Restock**: each item has its own schedule. A new version replaces the old one only after it's verified, and a
   failed restock leaves the working copy live.
5. **Share**: one switch makes everything available on your local network.

Restock runs as native macOS processes, with no Docker. A Go daemon (`restockd`) does the work, a menu-bar app manages
it on the Mac, and a web portal serves everyone on the network.

## What it can stock

The catalog goes well beyond [Project N.O.M.A.D.](https://www.projectnomad.us/): Wikipedia, Wiktionary, Wikivoyage
and Wikisource; MDWiki, MedlinePlus and military medicine; Survivor Library, US Army publications, Ready.gov and
Appropedia; iFixit and Stack Exchange repair and how-to sites; Khan Academy, PhET, LibreTexts and OpenStax; Project
Gutenberg; offline maps and place search from [Overture Maps](https://overturemaps.org/); and Ollama models such as
Qwen3, Llama 3.2 and gpt-oss. Later phases add Kolibri, DailyMed, USDA FoodData Central, Standard Ebooks, Meshtastic
firmware, Argos Translate, terrain and more. See the [catalog](docs/catalog.md).

## Documentation

| Document | What's in it |
|---|---|
| [Product](docs/product.md) | The pitch, who it's for, the core loop, starter kits, phases and non-goals |
| [Architecture](docs/architecture.md) | Components, the restock pipeline, storage pre-flight, maps, AI, networking, recovery and security |
| [Catalog](docs/catalog.md) | How catalog items are described, validated, signed and added, and the seed catalog |
| [Server setup](docs/server-setup.md) | Preparing a dedicated Mac to run unattended and recover from power cuts |
| [Admin API](api/admin.openapi.yaml) | OpenAPI contract between `restockd` and the menu-bar app (Unix socket) |
| [Portal API](api/portal.openapi.yaml) | OpenAPI contract between `restockd` and the LAN web portal |
| [API conventions](api/README.md) | What the two contracts share, and how to lint, bundle and generate code from them |

## Repository layout

```
docs/       product, architecture, catalog and server-setup documents
api/        OpenAPI contracts for the admin and portal APIs
catalog/    schema.json, kit.schema.json, items/*.yaml and kits/*.yaml
scripts/    validate_catalog.py
```

`restockd/` (Go), `portal/` (TypeScript), `app/` (SwiftUI) and `packaging/` will follow as the MVP is built.

## Requirements (planned)

- A Mac with Apple silicon running macOS 26 or later, ideally one that can stay on all the time
- Enough storage for what you choose: from about 60 GB for the smallest starter kit to several terabytes
- 16 GB of memory or more for the AI assistant

## Contributing

The catalog is the easiest place to start. Each source is one YAML file in `catalog/items/`. Read
[docs/catalog.md](docs/catalog.md), then check your change with:

```sh
uv run scripts/validate_catalog.py
```

## Licence

Restock is licensed under the [Apache License 2.0](LICENSE). The content it stocks is not part of Restock. Each item
carries its own licence and attribution, listed in the catalog and on the portal's Sources page.
