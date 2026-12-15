# The Snug Harbor catalog

The catalog is the list of everything Snug Harbor can stock: encyclopedias, medical references, survival and repair guides,
textbooks, books, maps, AI models and the runtimes that serve them. Each entry says where the content comes from, what
sizes it comes in, how to check its size before downloading, how often it changes, which licence it carries and which
Snug Harbor service serves it.

The catalog lives in this repository and is reviewed like code. Snug Harbor never scrapes or guesses: a source is only in the
catalog once someone has checked its URL, its licence and its size.

- [Where it lives and how it ships](#where-it-lives-and-how-it-ships)
- [Anatomy of an item](#anatomy-of-an-item)
- [Variants](#variants)
- [Parameters and regions](#parameters-and-regions)
- [Adapters](#adapters)
- [Size resolvers and pre-flight](#size-resolvers-and-pre-flight)
- [Verification](#verification)
- [Schedules](#schedules)
- [Serving, storage and dependencies](#serving-storage-and-dependencies)
- [Licences and attribution](#licences-and-attribution)
- [Starter kits](#starter-kits)
- [Custom items](#custom-items)
- [Seed catalog](#seed-catalog)
- [Adding or changing an item](#adding-or-changing-an-item)

## Where it lives and how it ships

| Path | What it is |
|---|---|
| `catalog/schema.json` | JSON Schema (draft 2020-12) for one item. The admin API refers to it directly. |
| `catalog/items/<id>.yaml` | One file per item. The file name is the item id. |
| `catalog/kit.schema.json` | JSON Schema for a starter kit. |
| `catalog/kits/<id>.yaml` | One file per starter kit. |
| `scripts/validate_catalog.py` | Validates items, kits and the links between them. CI runs it on every pull request. |

On every merge to `main`, CI builds and publishes three files to GitHub Pages under
`https://atiannicelli.github.io/snug-harbor/catalog/v1/`:

- `catalog.json`: every item and kit, converted from YAML, plus the build time and the commit it was built from. Its
  `version` is the UTC build time (for example `20261204T101500Z`).
- `regions.json`: countries and first-level regions (states, provinces) with names and bounding boxes, built from
  Overture divisions. The region picker uses it offline. The copy committed in `catalog/regions.json` has boxes only;
  the app bundles it, and the catalog job publishes it until a polygon build exists. The `regions` workflow
  (`.github/workflows/regions.yml`) checks the Overture STAC catalog twice a week, and for a new release builds
  `regions.json` with simplified polygons, then signs and publishes the catalog with it. Later catalog publishes keep
  that file unless the committed one is from a newer release. See [regions.json](#regionsjson) for the format.
- `catalog.json.minisig` and `regions.json.minisig`: [minisign](https://jedisct1.github.io/minisign/) (Ed25519)
  signatures. The public key is [`catalog/snug-harbor-catalog.pub`](../catalog/snug-harbor-catalog.pub), so anyone can check a
  download with `minisign -Vm catalog.json -p snug-harbor-catalog.pub`.

`harbord` checks for a new catalog once a day while online (and on demand through `POST /v1/catalog/sync`). It accepts
a catalog only if the signature verifies against the public key built into the app and the version is newer than the
one it has. The last good catalog is kept, so Snug Harbor works the same offline. The app also bundles the catalog from its
own release, so first-run setup works before the first sync.

A catalog update never changes what is stocked on its own. If an item you stock changes (for example a new variant or a
new source URL), the change applies at the next restock, which runs the usual pre-flight first. If an item is removed
from the catalog, your copy stays and is marked *retired*. It stays served but is no longer restocked.

## Anatomy of an item

```yaml
# yaml-language-server: $schema=../schema.json
schema_version: 1
id: wikipedia-en                 # kebab-case, matches the file name, never reused
title: Wikipedia (English)
summary: 'The whole English Wikipedia: ...'   # one or two sentences, at most 280 characters
category: reference
tags: [encyclopedia, wikipedia]
phase: mvp                       # mvp, 2 or 3
languages: [en]
homepage: https://en.wikipedia.org/
publisher: Wikimedia Foundation
source:
  adapter: kiwix-opds            # how to fetch it
  config:                        # adapter-specific, see below
    books: [{name: wikipedia_en_all, flavour: nopic}]
variants: [...]                  # the sizes it comes in
default_variant: nopic
licence: {spdx: CC-BY-SA-4.0, name: ..., url: ..., varies: true}
attribution: Wikipedia contributors, CC BY-SA 4.0. Packaged by Kiwix.
size: {resolver: kiwix-length, accuracy: exact}
schedule: {kind: on_release, check_every: P1W, window: {start: "01:00", end: "06:00"}}
serve: {service: kiwix, section: library}
storage: {dir: library}
requires: [runtime-kiwix-tools]
```

| Field | Required | Meaning |
|---|---|---|
| `schema_version` | yes | Always `1` for this schema. |
| `id` | yes | Stable kebab-case id. Never reuse an id for different content. |
| `title`, `summary` | yes | Shown in the catalog browser. `description` (Markdown) is optional and appears on the detail page. |
| `category` | yes | One of the categories below. |
| `phase` | yes | The release that can stock it. Later-phase items are listed as *coming later*. |
| `source` | yes | `adapter` plus its `config`. |
| `variants`, `default_variant` | yes | At least one variant. See [Variants](#variants). |
| `licence`, `attribution` | yes | See [Licences and attribution](#licences-and-attribution). |
| `source_code` | GPL, LGPL and AGPL items | `url` (with `{version}`) and `approx_bytes` of the matching source archive. See [Source code for copyleft items](#source-code-for-copyleft-items). |
| `size` | yes | How pre-flight finds the size. See [Size resolvers](#size-resolvers-and-pre-flight). |
| `schedule` | yes | The default restock schedule. Users can change it per stocked item. |
| `serve`, `storage` | yes | Which service serves it, which portal section lists it, and where it is stored. |
| `params` | no | Values the user supplies, such as a map region. |
| `requires` | no | Item ids needed at run time. They're added to the plan automatically. |
| `hidden` | no | `true` only for `runtime` items. Hidden items are added through `requires` and never shown in the browser. |
| `tags`, `languages`, `homepage`, `publisher` | no | Filtering and display. Languages are BCP 47 tags, `mul` or `zxx`. |
| `model` | ollama only | `family`, `capabilities` (`completion`, `tools`, `thinking`, `vision`, `embedding`), `roles` (`ask`, `vision`, `embedding`) and `context_length`. |
| `credentials` | opds-books only | What to ask the user for when a source needs an account. Snug Harbor stores the answer in the System keychain. |
| `notes` | no | Maintainer notes. Not shown to users. |

Categories: `reference`, `medical`, `survival`, `food-agriculture`, `repair-diy`, `education`, `books`, `computing`,
`communications`, `language`, `maps`, `ai`, `media`, `apps` and `runtime`.

## Variants

Most sources come in several sizes. Each variant has an `id`, a `title`, a `tier` (`essential`, `standard` or
`comprehensive`), an `approx_bytes` figure and optionally a `source` patch.

```yaml
source:
  adapter: kiwix-opds
  config:
    books: [{name: wikipedia_en_all, flavour: nopic}]
variants:
  - id: mini
    title: Introductions only
    tier: essential
    approx_bytes: 14386799616
    source:
      books: [{name: wikipedia_en_all, flavour: mini}]
  - id: nopic
    title: Full text, no images
    tier: standard
    approx_bytes: 52690707456
```

A variant's `source` is a [JSON Merge Patch (RFC 7396)](https://www.rfc-editor.org/rfc/rfc7396) applied to
`source.config`:

- Keys in the patch replace the same keys in the config.
- Arrays replace whole arrays.
- `null` deletes a key. For example, the `all` variant of `openstax-textbooks` sets `include: null` to drop the
  book list and take every book.

The validator applies every variant's patch and validates the result, so a patch can't produce an invalid config.

`approx_bytes` is the stored size the last time a maintainer checked. The catalog browser shows it before anything is
resolved. Pre-flight replaces it with a live figure from the size resolver. For regional items, `approx_note` names the
region it was measured on (the seed entries use Massachusetts).

Model variants also carry `ram_bytes`, the unified memory needed to run that variant at its default context length.
Pre-flight compares it with the Mac's memory.

Tiers drive two things: starter kits pick variants by tier, and when a plan doesn't fit, pre-flight suggests the next
smaller tier (comprehensive → standard → essential).

## Parameters and regions

`params` lists values the user supplies when stocking an item. Each parameter has a `name`, a `type` (`region`,
`string`, `integer`, `boolean` or `enum`), a `title`, `required`, and optionally `description`, `enum` and `default`.

The only parameter type the seed catalog uses is `region`, for regional maps and the search index. An adapter with
`extent: region` must declare `{name: region, type: region, required: true}`; `scripts/validate_catalog.py` enforces
this.

A **Region** value looks like this:

```json
{
  "id": "085d2fbf-...",
  "name": "Massachusetts",
  "bbox": [-73.508, 41.187, -69.858, 42.887],
  "geometry": {"type": "Polygon", "coordinates": [[...]]}
}
```

- `bbox` is `[west, south, east, north]` in WGS 84 degrees. It is required. West may be greater than east for a box
  that crosses the antimeridian.
- `id` is set when the region comes from `regions.json`. It is the Overture division id.
- `geometry` is an optional GeoJSON Polygon or MultiPolygon. When present, map extracts are clipped to it rather than
  to the box, which saves space for irregular shapes.

The same item can be stocked more than once with different parameters, for example a regional map of your state and
another of the state next door. Each is a separate stock entry with its own schedule.

### regions.json

`harbord catalog regions` builds `regions.json` from an Overture release's `division_area` GeoParquet files:

```json
{
  "schema_version": 1,
  "version": "20261206T023932Z",
  "built_at": "2026-12-06T02:39:32Z",
  "release": "2026-11-18.0",
  "license": "ODbL-1.0",
  "attribution": "© OpenStreetMap contributors, © Overture Maps Foundation",
  "regions": [
    {"id": "c8ddabc7-...", "name": "Andorra", "subtype": "country", "country": "AD", "parent_name": null,
     "bbox": [1.4077, 42.4288, 1.7867, 42.656], "admin_level": 0},
    {"id": "6f76dcc3-...", "name": "Andorra la Vella", "subtype": "region", "country": "AD",
     "parent_name": "Andorra", "parent_id": "c8ddabc7-...", "bbox": [1.4603, 42.4735, 1.5484, 42.5229],
     "admin_level": 1}
  ]
}
```

- `release` (top level) is the Overture release the regions were built from. `version` is the build time.
- `license` and `attribution` (top level) are the terms of Overture's divisions data, which includes OpenStreetMap
  data: ODbL 1.0, credited as "© OpenStreetMap contributors, © Overture Maps Foundation". The builder always writes
  them, and `harbord catalog build` refuses a `regions.json` without them. Readers ignore fields they don't know.
- `subtype` is `country` or `region`. Overture dependencies (Puerto Rico, Greenland and so on) are listed as
  `country`. When a country and a dependency share a code, the country wins.
- `country` is the ISO 3166-1 alpha-2 code. `parent_name` and `parent_id` point a region at its country.
- `local_name` is the name in the region's own language, when it differs from `name`. `admin_level` is Overture's
  level (0 for countries, 1 for regions).
- `bbox` is `[west, south, east, north]`; west is greater than east across the antimeridian.
- `geometry` is optional: a simplified GeoJSON Polygon or MultiPolygon that contains the region's land area. Only the
  polygon build has it. harbord uses it to clip regional extracts, but the admin API's `GET /v1/regions` never
  returns it. A region parameter that carries an `id` and no `geometry` gets the polygon filled in from `regions.json`.

## Adapters

An adapter knows how to find the newest version of a source, how big it is, how to download and verify it, and how to
turn it into what the service needs. Each adapter's `config` has its own schema (`$defs/config-<adapter>`).
`source.config` in the schema accepts any of them; `scripts/validate_catalog.py` checks that it is the one for the
item's adapter.

| Adapter | Use it for | Key config | Version comes from |
|---|---|---|---|
| `kiwix-opds` | ZIM files from the Kiwix library | `books: [{name, flavour}]`, where flavour is `""`, `mini`, `nopic` or `maxi` | The newest OPDS entry with that name and flavour |
| `http-file` | One file at a fixed URL | `url`, `filename`, `checksum`, `unpack`; `bytes` and `version` when pinned | Pinned `version`, else ETag, else Last-Modified |
| `http-index` | One or many files listed on an HTML page or in a JSON index | `index_url`, `format`; HTML: `link_pattern`; JSON: `items_path` (RFC 9535 JSONPath), `url_field`, optional `filter`, `version_field`, `size_field`, `key_field`; `select` (`newest` or `all`), `include`, `version_from` | The `version` regex group or `version_field`, the newest Last-Modified, or a hash of the sorted ETags |
| `github-release` | GitHub release assets | `repo`, `assets` (regexes), `include_prereleases`, `tag_pattern` | The release tag |
| `ollama-registry` | Ollama models | `model`, `tag`, optional `registry` | The manifest digest |
| `overture-pmtiles` | Overture map tiles | `themes`, `extent` (`global` or `region`), `release` (`latest` or pinned), `min_zoom`, `max_zoom`, `overfetch` | The Overture release from the STAC catalog |
| `overture-geoparquet` | The offline place and address search index | `types`, `extent: region`, `output: sqlite-fts5-rtree`, `min_confidence`, `mirror` | The Overture release |
| `pmtiles-extract` | Other PMTiles archives (terrain, the Protomaps basemap) | `kind` (`basemap`, `terrain-rgb`, `overlay`), `extent`; either `url` or `builds_url` with `download_base` | The archive's ETag, or the newest build key |
| `kolibri-channel` | Kolibri channels (Phase 2) | `channel_id`, optional `studio_url` | The channel version on Kolibri Studio |
| `opds-books` | Ebook OPDS feeds (Phase 2) | `feed_url`, `formats`, `subjects`, `requests_per_minute` | The feed's `updated` time |
| `container-image` | Apple `container` images (Phase 3) | `image`, `platform` | The image digest |

Notes on the map adapters:

- **`overture-pmtiles`** reads the latest release from the STAC catalog at
  `https://stac.overturemaps.org/catalog.json`. It then cuts tiles from
  `https://tiles.overturemaps.org/<release>/<theme>.pmtiles` with `go-pmtiles extract`, which uses HTTP range
  requests, so only the tiles inside the region are downloaded. With `extent: global` and a low `max_zoom` it makes the
  world overview map.
- **`overture-geoparquet`** picks the release's GeoParquet files whose bounding boxes intersect the region from the
  STAC index. DuckDB, embedded in `harbord`, reads only the rows inside the region and writes a SQLite database with
  FTS5 (text search) and R*Tree (spatial) tables. Nothing needs DuckDB, or the internet, once the index is built.

## Size resolvers and pre-flight

Before anything downloads, pre-flight asks each item's size resolver for a live size:

| Resolver | How it works | Accuracy |
|---|---|---|
| `kiwix-length` | The `length` attribute of the OPDS acquisition link | exact |
| `http-head` | `Content-Length` from a HEAD request | exact |
| `http-range` | `Content-Range` from a one-byte range request, for servers that don't answer HEAD | exact |
| `index-field` | `size_field` from the JSON index, or the sum over every selected file | exact |
| `github-asset` | The asset `size` from the GitHub API | exact |
| `ollama-manifest` | The sum of layer sizes in the model manifest | exact |
| `pmtiles-dry-run` | `go-pmtiles extract --dry-run` for the region and zoom levels | exact |
| `geoparquet-estimate` | DuckDB row counts in the region times bytes per row, measured per type | estimate |
| `kolibri-studio` | The channel's published size from Kolibri Studio | exact |
| `opds-estimate` | Entries in the feed times the average file size of a sample | estimate |
| `oci-manifest` | The sum of layer sizes in the image manifest | exact |
| `pinned` | `bytes` in the config (pinned runtimes) | exact |

The resolver returns the **download size**. Three optional fields turn that into what pre-flight needs:

- `stored_ratio` (default 1): stored size ÷ download size, for items that grow or shrink when unpacked or built.
- `work_ratio` (default 0): extra temporary space while unpacking or building, as a multiple of the download size.
- `overhead_bytes`: fixed space once stocked, for indexes, metadata and caches.

For a restock, the old copy stays live while the new one downloads, so the **peak** for an item is the space it already
uses plus the new download plus its work space. Pre-flight adds up stored sizes, overheads and the largest single peak
per volume, then keeps a reserve of 10% of the volume or 20 GB, whichever is larger. See
[architecture.md](architecture.md#storage-pre-flight) for the full model.

## Verification

`checksum` says how to verify a download:

| Kind | Where the hash comes from |
|---|---|
| `meta4` | The Metalink file next to the download (Kiwix publishes one for every ZIM file) |
| `sidecar` | A checksum file at the download URL plus `url_suffix`, parsed with `pattern` |
| `index` | The index the file was found in, parsed with `pattern` |
| `pinned` | `value` in the catalog, for pinned runtimes |
| `none` | No published hash. The size and format checks still apply |

`pattern` is a regex with a `hash` group, plus an optional `file` group when one checksum page lists several files.
`algorithm` is `sha256` (default), `sha1`, `md5` or `blake3`. Ollama models are verified by their content-addressed
layer digests.

Every new version also passes a format check (a ZIM opens, a PMTiles header reads, a SQLite database passes
`PRAGMA integrity_check`) and a service health check before it replaces the old one.

## Schedules

| `kind` | Meaning | Fields |
|---|---|---|
| `on_release` | Check the source every `check_every` and restock when it publishes a newer version | `check_every` |
| `interval` | Every `every`, fetch again and replace only if the content changed (for sources without versions) | `every` |
| `manual` | Only when the user asks | none |

Durations are ISO 8601 (`P1D`, `P1W`, `P1M`). `window` (`start` and `end` as `HH:MM`, local time, may wrap past
midnight) keeps big downloads to the night. The seed catalog uses these defaults:

- Wikimedia sources: weekly checks, because Kiwix rebuilds them about monthly in rotation.
- Other ZIM files: monthly checks.
- Overture: weekly checks. Releases are monthly.
- Models: weekly checks.
- Pinned runtimes: daily checks. They only change when a Snug Harbor release or a catalog update changes the pin.
- Downloads over 10 GB: an `01:00`–`06:00` window.

Users can change any of these per stocked item, and can always restock now.

## Serving, storage and dependencies

`serve.service` names the Snug Harbor service that serves the item: `kiwix`, `maps`, `search`, `ollama`, `files`,
`kolibri`, `books`, `apps`, `tools`, `jellyfin` or `runtime`. `serve.section` names the portal section that lists it:
`library`, `maps`, `ask`, `learn`, `media`, `apps`, `files`, `tools` or `none`.

`storage.dir` is the folder under `<volume>/SnugHarbor/` the item is stored in. `storage.prefer: fast` asks the volume
picker to prefer the internal SSD. Models use it so they load faster.

`requires` lists other item ids, usually hidden runtimes such as `runtime-kiwix-tools` or `runtime-ollama`. Plans add
them automatically, and they stay stocked while anything needs them. An item may not require an item from a later
phase, and requirements may not form a cycle.

## Licences and attribution

`licence.spdx` is an [SPDX licence expression](https://spdx.org/licenses/). Licences with no SPDX id use
`LicenseRef-<name>`, with `name`, `url` and `notes` explaining them. Collections whose parts differ join licences with
`AND` and set `varies: true`. Snug Harbor then records each file's licence at stock time where the source provides one.

`attribution` is shown on the portal's Sources page and, for map items, on the map itself.

Snug Harbor downloads only from the publisher (or its official mirror) and never re-hosts content. Sharing on your local
network is still redistribution, though, so `licence.review: true` flags items whose redistribution terms are unclear.
The catalog browser and the kit picker show a note on those items, and a plan that includes one asks the user to
confirm before it applies.

The seed items that were flagged have been reviewed against the publishers' own terms. Each item's `licence.notes` has
the details and source links.

| Item | Result | Finding |
|---|---|---|
| `argos-translate` | Cleared | The software is [MIT or CC0](https://github.com/argosopentech/argos-translate/blob/master/README.md); the OPUS-MT-derived models are [CC BY 4.0](https://github.com/Helsinki-NLP/Opus-MT). |
| `army-publications` | Cleared | US Government work, and the [Army Publishing Directorate](https://armypubs.army.mil/Footer/PrivacyNotice.aspx) says unmarked content may be distributed or copied. |
| `librepathology` | Cleared | [CC BY-NC-SA 4.0](https://librepathology.org/wiki/Libre_Pathology:About) (not CC BY-SA 3.0 as first listed); fine for non-commercial sharing with credit. |
| `mapterhorn-terrain` | Cleared | Only CC BY-style, CC0, public-domain and open-government sources, and [Mapterhorn](https://mapterhorn.com/faq) allows offline storage and self-hosting. |
| `survivor-library` | Cleared | The publisher [states](https://web.archive.org/web/20171204031556/http://www.survivorlibrary.com/?page_id=2599) every book is public domain or out of copyright; that claim isn't checked book by book. |
| `cd3wd` | Flagged | No licence; the [project](https://cd3wdproject.com/) invites free distribution, but its documents belong to third parties and Kiwix's [permission request](https://github.com/openzim/zim-requests/issues/1543) has no reply. |
| `crashcourse` | Flagged | No Creative Commons licence found; [the site](https://thecrashcourse.com/downloads/) says all rights reserved. |
| `medlineplus` | Flagged | The ZIM includes the A.D.A.M. encyclopedia, AHFS drug monographs and Natural Medicines monographs, which [need the owners' permission](https://medlineplus.gov/about/using/usingcontent/) to copy or distribute. |
| `zimgit-preparedness` | Flagged | Kiwix states no source or licence, and the collections include modern copyrighted books. |

The four flagged items stay in the starter kits for now, still marked for review, and their licensing may need
revisiting.

### Source code for copyleft items

GPL, LGPL and AGPL items must have a `source_code` entry, which the validator checks. `url` is the source archive for
one release, with `{version}` standing for the version id the adapter reports (the release tag for `github-release`,
the matched version for `http-index`, the configured `version` for `http-file`). `approx_bytes` is the archive's size.

```yaml
source_code:
  url: https://download.kiwix.org/release/kiwix-tools/kiwix-tools-{version}.tar.xz
  approx_bytes: 540000
```

The portal's Sources page shows the licence and links to the source archive for the exact stocked version wherever it
lists the item, and the Phase 2 Apps page will do the same next to each download. When `approx_bytes` is at most 50 MB,
Snug Harbor also downloads the archive during the restock, keeps it in a `source/` folder next to the item and serves it
from `/files/{stock_id}/source/`, so the source is on the LAN as well. Pre-flight and kit sizes count it. The 50 MB
limit covers a single project's tagged source tree, which is all the seed items need (Meshtastic Android is the
largest at about 49 MB), while leaving out multi-gigabyte trees such as a whole OS image's sources. If the download
fails or the archive turns out to be larger than 50 MB, the item still stocks and the portal links to the publisher's
copy instead.

## Starter kits

A kit is a named list of items and variants sized for a drive. Choosing one in onboarding creates a pre-flight plan, so
the user sees exactly what it needs on *their* drives before anything downloads.

```yaml
schema_version: 1
id: pocket-128gb
title: Pocket (128 GB)
summary: The essentials for a small drive ...
phase: mvp
drive_bytes: 128000000000     # the drive the kit is designed for
target_bytes: 90000000000     # budget for the kit's stored size
items:
  - item: wikipedia-en
    variant: mini
  - item: overture-region
    variant: essential
    params: {region: ask}     # ask once in onboarding, use for every regional item
```

The validator checks that a kit's items exist, aren't hidden, aren't from a later phase, and have the variants and
parameters it names. It also checks that the kit fits its drive the same way pre-flight does: stored size, plus the
largest item's replacement peak, plus the reserve, must be no more than `drive_bytes`.

| Kit | Items | Stored size (approx) | For |
|---|---|---|---|
| `pocket-128gb` | 27 | 58 GB | Essentials: Wikipedia introductions, medical and preparedness guides, repair, regional maps and a 4B model |
| `household-512gb` | 40 | 263 GB | Full Wikipedia, every medical, food and repair source, the survival guides except Survivor Library, textbooks, practical books, detailed maps with address search, and an 8B model |
| `community-2tb` | 51 | 1.1 TB | Everything in the household kit at full size, plus Survivor Library, Khan Academy, all of Project Gutenberg, Stack Overflow, Spanish Wikipedia and larger models |
| `archive-8tb` | 52 | 1.1 TB | The whole MVP catalog at its largest, with room for country-sized maps, Phase 2 items and growth |

Regional map sizes depend on the region. The figures above use Massachusetts.

## Custom items

Users can add their own sources from the menu-bar app (`POST /v1/catalog/custom-items`). A custom item uses the same
schema with three limits:

- The adapter is `http-file`, `http-index` or `kiwix-opds` (any ZIM URL).
- Its id is prefixed `custom-`.
- The user supplies the title, category and licence, and confirms they may use the content.

Custom items live only on that Mac. They go through the same pre-flight, verification and restock pipeline as catalog
items.

## Seed catalog

The seed catalog has 76 items: 55 for the MVP (including 3 hidden runtimes) and 21 for Phase 2. Sizes are the
`approx_bytes` of each variant when the entry was written, and the default variant is in bold.

### MVP

| Id | Title | Adapter | Variants | Licence |
|---|---|---|---|---|
| **Reference** | | | | |
| `wikipedia-en` | Wikipedia (English) | kiwix-opds | mini 14.4 GB, **nopic 52.7 GB**, maxi 127.4 GB | CC-BY-SA-4.0 |
| `wikipedia-en-top` | Wikipedia: top articles | kiwix-opds | mini 0.3 GB, nopic 2.7 GB, **maxi 7.0 GB** | CC-BY-SA-4.0 |
| `wikipedia-en-simple` | Simple English Wikipedia | kiwix-opds | mini 0.5 GB, nopic 1.1 GB, **maxi 3.1 GB** | CC-BY-SA-4.0 |
| `wikipedia-es` | Wikipedia (Spanish) | kiwix-opds | mini 4.1 GB, **nopic 13.3 GB**, maxi 36.5 GB | CC-BY-SA-4.0 |
| `wiktionary-en` | Wiktionary (English) | kiwix-opds | **nopic 14.8 GB** | CC-BY-SA-4.0 |
| `wikivoyage-en` | Wikivoyage (English) | kiwix-opds | nopic 0.3 GB, **maxi 1.1 GB** | CC-BY-SA-4.0 |
| **Medical** | | | | |
| `mdwiki-en` | WikiProjectMed medical encyclopedia | kiwix-opds | **maxi 2.3 GB**, videos 10.8 GB | CC-BY-SA-4.0 |
| `wikipedia-en-medicine` | Wikipedia: medicine | kiwix-opds | mini 0.2 GB, nopic 1.0 GB, **maxi 1.9 GB** | CC-BY-SA-4.0 |
| `medlineplus` | MedlinePlus | kiwix-opds | **all 1.9 GB** | LicenseRef-MedlinePlus |
| `cdc-travelers-health` | CDC Travelers' Health | kiwix-opds | **all 178 MB** | US government work |
| `nhs-medicines` | NHS medicines A to Z | kiwix-opds | **all 15 MB** | OGL-UK-3.0 |
| `military-medicine` | Military medicine manuals | kiwix-opds | **all 65 MB** | US government work |
| `borden-institute` | Borden Institute medical textbooks | kiwix-opds | **all 6.1 GB** | US government work |
| `librepathology` | Libre Pathology | kiwix-opds | **maxi 79 MB** | CC-BY-NC-SA-4.0 |
| **Survival** | | | | |
| `survivor-library` | Survivor Library | kiwix-opds | **all 220.3 GB** | LicenseRef-Survivor-Library |
| `army-publications` | US Army publications | kiwix-opds | **all 8.2 GB** | US government work |
| `ready-gov` | Ready.gov | kiwix-opds | **en 2.1 GB**, en-es 4.1 GB | US government work |
| `zimgit-preparedness` | Preparedness guides (zimgit) | kiwix-opds | essential 0.2 GB, **standard 0.9 GB** | LicenseRef-zimgit |
| `appropedia` | Appropedia | kiwix-opds | **maxi 0.6 GB** | CC-BY-SA-4.0 |
| `cd3wd` | CD3WD development library | kiwix-opds | **all 0.6 GB** | LicenseRef-CD3WD |
| `outdoors-qa` | The Great Outdoors Q&A | kiwix-opds | **all 142 MB** | CC-BY-SA |
| **Food and agriculture** | | | | |
| `usda-home-canning` | USDA Complete Guide to Home Canning | kiwix-opds | **all 20 MB** | US government work |
| `gardening-qa` | Gardening & Landscaping Q&A | kiwix-opds | **all 0.9 GB** | CC-BY-SA |
| `cooking-qa` | Seasoned Advice (cooking Q&A) | kiwix-opds | **all 0.2 GB** | CC-BY-SA |
| **Repair and DIY** | | | | |
| `ifixit` | iFixit repair guides | kiwix-opds | **all 3.6 GB** | CC-BY-NC-SA-3.0 |
| `diy-qa` | Home Improvement Q&A | kiwix-opds | **all 2.1 GB** | CC-BY-SA |
| `mechanics-qa` | Motor Vehicle Maintenance & Repair Q&A | kiwix-opds | **all 0.3 GB** | CC-BY-SA |
| `woodworking-qa` | Woodworking Q&A | kiwix-opds | **all 107 MB** | CC-BY-SA |
| `electronics-qa` | Electrical Engineering Q&A | kiwix-opds | **all 4.3 GB** | CC-BY-SA |
| **Communications** | | | | |
| `ham-radio-qa` | Amateur Radio Q&A | kiwix-opds | **all 77 MB** | CC-BY-SA |
| **Education** | | | | |
| `khan-academy` | Khan Academy (Kiwix) | kiwix-opds | **all 180 GB** | CC-BY-NC-SA-3.0 |
| `phet` | PhET interactive simulations | kiwix-opds | **all 115 MB** | CC-BY-4.0 |
| `libretexts` | LibreTexts open textbooks | kiwix-opds | **essential 7.0 GB**, standard 8.8 GB, all 17.3 GB | LicenseRef-LibreTexts |
| `openstax-textbooks` | OpenStax textbooks (PDF) | http-index | **essential 2.4 GB**, all 8.5 GB | CC-BY-4.0 AND CC-BY-NC-SA-4.0 |
| `ted-ed` | TED-Ed lessons | kiwix-opds | **all 6.4 GB** | CC-BY-NC-ND-4.0 |
| `crashcourse` | CrashCourse | kiwix-opds | **all 24.7 GB** | LicenseRef-CrashCourse |
| `wikibooks-en` | Wikibooks (English) | kiwix-opds | nopic 3.5 GB, **maxi 4.7 GB** | CC-BY-SA-4.0 |
| `wikiversity-en` | Wikiversity (English) | kiwix-opds | nopic 1.6 GB, **maxi 2.1 GB** | CC-BY-SA-4.0 |
| **Books** | | | | |
| `gutenberg` | Project Gutenberg (English) | kiwix-opds | **practical 14.5 GB**, practical-science 27.4 GB, all 221.3 GB | LicenseRef-Project-Gutenberg |
| `wikisource-en` | Wikisource (English) | kiwix-opds | **nopic 3.9 GB**, maxi 8.6 GB | CC-BY-SA-4.0 |
| **Computing** | | | | |
| `devdocs` | DevDocs programming references | kiwix-opds | **essential 14 MB**, all 43 MB | LicenseRef-DevDocs |
| `stackexchange-computing` | Computing Q&A (Stack Exchange) | kiwix-opds | essential 1.9 GB, **standard 8.7 GB** | CC-BY-SA |
| `stackoverflow` | Stack Overflow | kiwix-opds | **all 114.9 GB** | CC-BY-SA |
| `freecodecamp` | freeCodeCamp curriculum | kiwix-opds | **all 12 MB** | BSD-3-Clause |
| **Maps** | | | | |
| `overture-overview` | World overview map | overture-pmtiles | **z6 1.8 GB**, z8 9.7 GB | ODbL-1.0 |
| `overture-region` | Regional map | overture-pmtiles | essential 1.2 GB, **standard 1.6 GB**, comprehensive 2.0 GB (Massachusetts) | ODbL-1.0, CDLA-Permissive-2.0 and address licences |
| `overture-search` | Offline place and address search | overture-geoparquet | places 0.35 GB, **places-addresses 2.1 GB** (Massachusetts, estimate) | CDLA-Permissive-2.0, ODbL-1.0 and address licences |
| `openstreetmap-wiki` | OpenStreetMap wiki | kiwix-opds | **nopic 0.5 GB**, maxi 1.2 GB | CC-BY-SA-2.0 |
| **AI** | | | | |
| `ollama-qwen3` | Qwen3 chat model | ollama-registry | 4b 2.5 GB, **8b 5.2 GB**, 30b 18.6 GB | Apache-2.0 |
| `ollama-llama3-2` | Llama 3.2 chat model | ollama-registry | 1b 1.3 GB, **3b 2.0 GB** | Llama 3.2 Community License |
| `ollama-gpt-oss` | gpt-oss chat model | ollama-registry | **20b 13.8 GB** | Apache-2.0 |
| `ollama-nomic-embed-text` | Nomic text embeddings | ollama-registry | **latest 270 MB** | Apache-2.0 |
| **Runtimes (hidden)** | | | | |
| `runtime-kiwix-tools` | kiwix-serve | http-file | **macos-arm64 10 MB** | GPL-3.0-or-later |
| `runtime-ollama` | Ollama | http-file | **macos-arm64 191 MB** | MIT |
| `runtime-map-assets` | Map fonts and icons | http-file | **macos-arm64 6 MB** | OFL-1.1 AND MIT |

"CC-BY-SA" for Stack Exchange sites is `CC-BY-SA-4.0 AND CC-BY-SA-3.0`: older posts are 3.0, newer posts 4.0.

### Phase 2

| Id | Title | Adapter | Variants | Licence |
|---|---|---|---|---|
| `dailymed-labels` | DailyMed drug labels | http-index | **rx 16.9 GB**, rx-otc 50 GB, all 57.3 GB | US government work |
| `usda-fooddata-central` | USDA FoodData Central | http-index | **foundation 1 MB**, full 485 MB | CC0-1.0 |
| `fcc-uls-amateur` | FCC amateur radio licence database | http-file | **all 193 MB** | US government work |
| `meshtastic-firmware` | Meshtastic firmware | github-release | **common 257 MB**, all 272 MB | GPL-3.0-only |
| `kolibri-khan-academy-en` | Khan Academy (Kolibri, English) | kolibri-channel | **all 67.8 GB** | CC-BY-NC-SA-3.0 |
| `kolibri-african-storybook` | African Storybook (Kolibri) | kolibri-channel | **all 8.7 GB** | CC-BY-4.0 |
| `standard-ebooks` | Standard Ebooks | opds-books | **all 2.0 GB** (needs a Patrons Circle account) | CC0-1.0 |
| `raspberry-pi-os-lite` | Raspberry Pi OS Lite (64-bit) | http-index | **arm64 562 MB** | LicenseRef-Raspberry-Pi-OS |
| `tool-cyberchef` | CyberChef | github-release | **web 83 MB** | Apache-2.0 |
| `argos-translate` | Argos Translate language packs | http-index | spanish 373 MB, **major 820 MB**, all 9.0 GB | (MIT OR CC0-1.0) AND CC-BY-4.0 |
| `mapterhorn-terrain` | Terrain and hillshading (Mapterhorn) | pmtiles-extract | z10 11 MB, **z12 101 MB** (Massachusetts) | LicenseRef-Mapterhorn |
| `protomaps-basemap` | OpenStreetMap basemap (Protomaps) | pmtiles-extract | **full 510 MB** (Massachusetts) | ODbL-1.0 |
| `ollama-gemma3` | Gemma 3 vision model | ollama-registry | **4b 3.4 GB**, 12b 8.2 GB | Gemma Terms of Use |
| `ollama-qwen2-5vl` | Qwen2.5-VL vision model | ollama-registry | **7b 6.0 GB** | Apache-2.0 |
| `jellyfin` | Jellyfin media server | http-index | **macos-arm64 120 MB** | GPL-2.0-only |
| `app-kiwix-android` | Kiwix for Android | http-index | **android 30 MB** | GPL-3.0-or-later |
| `app-meshtastic-android` | Meshtastic for Android | github-release | **android 42 MB** | GPL-3.0-only |
| `app-organic-maps-android` | Organic Maps for Android | github-release | **android 66 MB** | Apache-2.0 |
| `runtime-python` | Python 3.12 (hidden) | http-file | **macos-arm64 25 MB** | Python-2.0 |
| `runtime-uv` | uv (hidden) | github-release | **macos-arm64 15 MB** | MIT OR Apache-2.0 |
| `runtime-kolibri` | Kolibri (hidden) | github-release | **pex 105 MB** | MIT |

## Adding or changing an item

1. Check the source by hand: the download URL works, the publisher is the original (or its official mirror), and the
   licence allows redistribution on a private network. If you aren't sure about the licence, set `licence.review: true`
   and explain in `licence.notes`.
2. Create `catalog/items/<id>.yaml` starting with `# yaml-language-server: $schema=../schema.json`, so editors validate
   as you type. Copy a similar item as a starting point.
3. Measure each variant and set `approx_bytes`. For regional items, measure Massachusetts and set `approx_note`.
4. Pick a schedule that matches how often the publisher actually updates.
5. Run the validator from the repository root:

   ```sh
   uv run scripts/validate_catalog.py
   ```

   It checks every item and kit against its schema (with format checks) plus the rules the schema leaves out so that
   code generators can read it: each adapter's own config, `region` params for regional extents, a `value` for pinned
   checksums, the `http-index` fields each format needs, `url` or `builds_url` for `pmtiles-extract`, `credentials`
   for `opds-books`, and the fields each schedule kind needs. It also checks that ids match file names, that variant ids
   are unique and `default_variant` exists, that every variant's merged config is valid, that `requires` entries exist
   with no cycles or later-phase dependencies, that `model` appears only on Ollama items, that only runtimes are hidden,
   that GPL, LGPL and AGPL items have `source_code`, and that kits reference real items, variants and parameters and fit
   their drives.
6. Open a pull request that says where the item comes from and how you checked its licence and size.

Changing an `id` is a breaking change, because stock entries refer to it. Add a new item and retire the old one
instead.
