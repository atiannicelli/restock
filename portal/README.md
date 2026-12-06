# Restock portal

The web app people on the home network open at `http://restock.local`. It is a static Preact single-page app that talks only to the restockd gateway through the portal API in [`api/portal.openapi.yaml`](../api/portal.openapi.yaml).

## Develop

```sh
npm ci
npm run dev          # http://localhost:5173 against the built-in mock API
RESTOCK_TARGET=http://restock.local npm run dev   # against a running restockd instead
```

The mock in `mock/` implements the whole portal API with fixtures, synthetic PMTiles for Burlington, Vermont, and a scripted Ask stream. `POST /__mock/state` with `{ "reset": true, "connectivity": "online", "askAvailable": false, "uploadsAllowed": false }` changes what it reports. In Ask, questions about the cold or water get scripted answers with citations, "slow" slows the stream down and "fail" makes it fail.

After changing the contract, run `npm run gen:api` to regenerate `src/api/schema.d.ts`.

## Build

```sh
npm run build
```

This writes the static site to `dist/`, which restockd embeds and serves from the gateway root. The build then runs `scripts/check-offline.mjs`, which fails if anything in `dist/` refers to another host. Fonts, glyphs, map icons and styles are all bundled, so the portal works with no internet connection.

## Test

```sh
npm run lint
npm run typecheck
npm test                                     # unit tests, including the mock against the contract
npx playwright install --only-shell chromium
npm run e2e                                  # desktop and phone end-to-end tests against the mock
```

The end-to-end tests fail on any console error, CSP violation or request to another host, and run axe accessibility checks on each section.
