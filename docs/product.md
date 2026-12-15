# Snug Harbor: product description

**Your internet, stocked for when it's gone.**

Snug Harbor turns a Mac into a personal offline internet. Pick what matters, such as Wikipedia, medical references, survival
manuals, repair guides, textbooks, maps of your region and a local AI assistant. Snug Harbor shows how much space your
selection needs, downloads it and keeps it up to date on your schedule. On your home network Snug Harbor shares it all the
time: every phone, tablet and laptop on your Wi-Fi can open `http://harbor.local` to search the library, read maps,
look up the nearest hospital or ask the AI, and to watch the household's films and play its music. People use it every
day, so they already know where it is when the internet goes down. None of it needs the internet.

Snug Harbor is free and open source (Apache 2.0). It never hosts or resells content: it downloads each item directly from
its publisher and shows that publisher's licence and attribution.

## Who it's for

- **Households and preppers** who want medical, survival, repair and reference knowledge on hand during a long outage,
  a storm or an evacuation.
- **Rural and remote users** with slow, expensive or unreliable connections, who want a library that works at local
  network speed all the time.
- **Schools, libraries and community centres** that want an offline encyclopedia, textbooks, Khan Academy and maps for
  a room full of devices.
- **Emergency volunteers and community responders** (CERT teams, amateur radio operators, mesh network builders) who
  need maps, place search, medical references and radio material where the network is down.

What they have in common is a spare Apple-silicon Mac, such as a Mac mini, that can stay switched on, and a drive to
fill.

## The core loop: Choose, Pre-flight, Stock, Snug Harbor, Share

### 1. Choose

On first launch, the onboarding wizard asks where to keep the stockpile (the internal disk, one or more external drives,
or both). It then offers a **starter kit** sized to the drive, or lets you pick items one by one from the catalog.

Each catalog item comes in **variants**: Wikipedia as introductions only, full text without images, or full with images;
a regional map with or without buildings and addresses; an AI model sized for 16, 24 or 48 GB of memory. Maps and the
place search ask for a **region**: a country, state or province from the built-in list, or a box drawn on a map.

You can also add your own sources by URL, such as a ZIM file or a document your community publishes.

### 2. Pre-flight

Before anything downloads, Snug Harbor shows a **storage plan** for each drive:

- the space each item, category and drive needs once stocked;
- the **peak** while an item is being replaced, because the old copy stays live until the new one is verified;
- runtime overhead for the services, indexes and models;
- a **safety reserve** of 10% of the drive or 20 GB, whichever is larger;
- the drive's free space, the total download size and an estimated time at your measured connection speed;
- for AI models, whether each one fits the Mac's memory as well as its disk.

The plan is green when it fits comfortably, amber when it's tight and red when it won't fit. A red plan is blocked.
Snug Harbor suggests fixes, such as a smaller variant, a smaller region, a lower map zoom, a smaller model or another drive.
You can still override after confirming that you understand the risk.

Sizes come from the publishers wherever possible: Kiwix lists the exact size of every ZIM file, and map extracts are
measured with a dry run before anything is fetched. Each figure is labelled *exact* or *estimate*.

### 3. Stock

Downloads come straight from each publisher. They resume after interruptions and are checked against the publisher's
checksum where one exists. Every file then passes a format check before it goes live. Big downloads run one at a time,
and you can set a bandwidth cap and a night-time window.

### 4. Snug Harbor

Every item has its own schedule: check every day, week or month, restock when the publisher releases a new version, or
only when you ask. You can **restock now** at any time.

A new version replaces the old one only once it has downloaded, verified and passed a health check. Snug Harbor doesn't
keep old versions, which saves space. If anything fails, the copy you already have stays live and Snug Harbor tells you
why. Before every scheduled restock it runs the storage pre-flight again, because new versions can be bigger. If an
item no longer fits, Snug Harbor skips it, keeps the current copy and alerts you.

### 5. Share

**Share on the network** decides when other devices on your network can reach Snug Harbor. It has three choices:

| Choice | What happens |
|---|---|
| **Always on home networks** (the default) | Sharing is on whenever the Mac is on a network you've marked as home |
| **Only during an outage** | On a home network, sharing switches on by itself once the internet has been down for a few minutes. It can also switch off again when the internet is back |
| **Off** | Sharing is on only when you switch it on from the menu bar |

Snug Harbor never shares by itself on a network that isn't marked as home, such as café or hotel Wi-Fi. The menu-bar switch
works in every mode. If you switch sharing off on a home network while it's set to always share, it stays off until you
switch it on again, the Mac joins another network or you change the setting. Turning sharing off closes the portal and
the media server together.

Sharing uses your existing router: Snug Harbor advertises `harbor.local` and shows the Mac's IP address and a QR code for
devices that can't resolve `.local` names.

Anyone on the network can read everything. Only someone at the Mac itself can change what's stocked or turn sharing
on and off.

## What people see on the network

The portal at `http://harbor.local` works on any phone, tablet or laptop browser and loads nothing from the internet.

| Section | What it offers |
|---|---|
| **Home** | Whether the internet is up, what's stocked and how fresh it is, and the IP address and QR code |
| **Library** | Search across every encyclopedia, manual and guide, and read them in the browser |
| **Maps** | Pan and zoom the regional map and world overview; search for places and addresses; find the nearest hospital, pharmacy, shelter, water or fuel. Browsers don't share location with a plain-http page, so on the LAN you long-press the map to mark where you are |
| **Ask** | Chat with the local AI. Answers come from your library and maps, with links to the local pages they used. Upload a document to ask about it (if the admin allows uploads) |
| **Learn** *(Phase 2)* | Kolibri courses and Khan Academy exercises |
| **Media** *(Phase 2)* | Movies, TV, music and audiobooks through Jellyfin at `http://harbor.local/media`, with a QR code for setting up the Jellyfin apps on phones and TVs |
| **Photos** *(Phase 3)* | The household's photo library through Immich at `http://harbor.local:2283`. The Immich phone app backs up the phone's photos to the Mac whenever it's on the home Wi-Fi |
| **Get apps** *(Phase 2)* | Installers for offline apps such as Kiwix, Organic Maps and Meshtastic, for phones and laptops |
| **Sources** | Every stocked item's publisher, licence, attribution and version |

## On the Mac

The **menu-bar app** is where the owner runs Snug Harbor:

- **Onboarding wizard**: pick drives, run the server-readiness checklist (see [server-setup.md](server-setup.md)) and
  choose a starter kit.
- **Catalog**: browse and search the catalog, compare variants and add items to a plan.
- **Stock list**: what's stocked, where, which version and how fresh; change a schedule; restock now; move an item to
  another drive.
- **Storage plan**: the pre-flight sheet for every change.
- **Activity**: running and queued jobs with progress, and the history of past restocks.
- **Sharing**: the LAN switch, the **Share on the network** setting, which networks are home, the address and QR code,
  and connectivity status.
- **Media**: add Jellyfin and choose the drive its media folders are on; see whether it's running, the space it uses and
  whether Time Machine backs it up; approve or roll back Jellyfin versions; and keep the **People** list, which creates
  each person's account.
- **Readiness**: a check that every service answers and every page loads with no internet, plus a guided "unplug the
  router" drill.
- **Alerts and logs**.

## Starter kits

Starter kits are curated selections sized for common drives. Each kit is just a plan, so pre-flight checks it against your
actual drives before anything downloads.

| Kit | Drive | Stored size (approx) | What's in it |
|---|---|---|---|
| **Pocket** | 128 GB | 58 GB | Wikipedia introductions and top articles with images, Simple English Wikipedia, Wikivoyage, medical references, Army manuals, Ready.gov and preparedness guides, Appropedia, canning, gardening, cooking, iFixit, PhET, OpenStax essentials, regional maps with place search, and a 4B AI model |
| **Household** | 512 GB | 263 GB | Full Wikipedia with images, every medical, food and repair source, the survival guides except Survivor Library, LibreTexts and OpenStax, Wikibooks, practical and science books from Project Gutenberg, programming references, detailed regional maps with address search, and 8B and 3B AI models |
| **Community** | 2 TB | 1.1 TB | Everything in Household at full size, plus Survivor Library, Khan Academy, TED-Ed, CrashCourse, all of Project Gutenberg, Stack Overflow, Spanish Wikipedia, Wikisource, Wikiversity, and 30B and gpt-oss models |
| **Archive** | 8 TB | 1.1 TB | The whole MVP catalog at its largest, leaving room for country-sized maps, Phase 2 sources and years of growth |

Regional maps scale with the region; the sizes above use Massachusetts.

## Scope by phase

### MVP

- The signed catalog with the seed items, and custom URLs.
- Stock list and per-item schedules.
- Storage pre-flight and the gate.
- The restock pipeline.
- The Kiwix library.
- Overture maps (regional extracts and a world overview) with a local map style.
- Offline place and address search.
- Ollama with the built-in Ask chat, using library and places tools, and document upload.
- The LAN gateway, Bonjour, the sharing switch and automatic sharing on home networks.
- The portal.
- The menu-bar app and onboarding wizard.
- A signed and notarized DMG and a Homebrew cask.

### Phase 2

- Kolibri channels.
- Sharing always on home networks, as the default of the **Share on the network** setting.
- Jellyfin for movies, TV, music and audiobooks. Snug Harbor installs, sets up and updates it, keeps its media folders on
  any drive Snug Harbor manages, creates a passwordless Household account, and creates people's accounts from the Mac app.
- An encrypted vault for personal documents.
- Tools such as CyberChef.
- The "Get apps" page for phones and laptops.
- Open WebUI as an optional add-on.
- Mapterhorn terrain and the Protomaps basemap.
- Argos offline translation.
- DailyMed, USDA FoodData Central, Standard Ebooks, Meshtastic firmware and the FCC amateur licence database.
- Vision models.

### Phase 3

- Extra apps as Apple `container` images, saved for offline re-creation. The first is Immich for photos, with its
  accounts in the same People list as Jellyfin's.
- Open media: opt-in catalog collections in a new Media category, such as LibriVox audiobooks, public-domain films from
  the Internet Archive, Musopen recordings, Creative Commons music from the Free Music Archive and NASA video. Each goes
  into its own read-only Jellyfin library.
- More languages and regional starter kits.
- Offline routing.
- Speech to text (Whisper) and text to speech (Piper).

## Non-goals

- **Hosting or redistributing content.** Snug Harbor downloads from publishers; it never mirrors or re-hosts their content.
- **Backups.** Snug Harbor doesn't make backups. It warns when your media isn't backed up, and never changes Time Machine
  settings itself. It keeps one verified copy of public content, and the Phase 2 vault holds a few important documents;
  neither is a backup.
- **Intel Macs, macOS before 26, or servers on iOS, Windows or Linux.** Any device with a browser can *use* Snug Harbor;
  only the server must be a Mac.
- **Anything that needs the internet at run time.** If a feature can't work offline after stocking, it doesn't ship.
- **Accounts of its own.** Snug Harbor has no accounts of its own; the accounts belong to Jellyfin and Immich and are
  created from the Mac app. Anyone on the network can use the portal.
- **Internet-facing access.** Snug Harbor serves your local network only. It has no remote access and no telemetry.
- **Running a Wi-Fi network.** Snug Harbor uses your existing router; it doesn't create a hotspot.
