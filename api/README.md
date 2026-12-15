# Snug Harbor APIs

Two OpenAPI 3.1 contracts define how the parts of Snug Harbor talk to each other. `harbord` implements both. The
menu-bar app and the portal are their only clients.

| Contract | Server | Client | Transport |
|---|---|---|---|
| [`admin.openapi.yaml`](admin.openapi.yaml) | `harbord` | SwiftUI menu-bar app | HTTP/1.1 over the Unix socket `/Library/Application Support/SnugHarbor/run/admin.sock`, base path `/v1` |
| [`portal.openapi.yaml`](portal.openapi.yaml) | `harbord` gateway | LAN web portal | HTTP on the gateway (loopback, plus the LAN when sharing is on), base path `/api/v1` |

The behaviour behind each endpoint is described in [docs/architecture.md](../docs/architecture.md). If the contract and
the architecture disagree, fix one of them in the same pull request.

## Shared conventions

Both contracts:

- use `snake_case` JSON, RFC 3339 UTC timestamps and integer byte sizes;
- prefix ids with their type and a ULID (`stk_`, `job_`, `pln_`, `alr_`, `doc_`, `rdy_`, `ses_`, `msg_`);
- return errors as RFC 9457 problem details with `type: urn:snug-harbor:problem:<code>` and the same `code`, listed in each
  contract's description;
- stream live updates as server-sent events whose `data:` lines each hold one JSON event, with a `type` discriminator;
- mark later-phase operations with `x-phase`, which return `501 not_implemented` until that phase ships;
- reference `catalog/schema.json` for manifest categories, licences, schedules and item configuration, so the manifest
  has one definition.

They differ in paging. Admin lists use cursors (`cursor` and `next_cursor`) because they change while you read them.
Portal searches are ranked result lists, so they use `limit` and `offset` with `next_offset`, which matches
kiwix-serve's own paging.

## Portal deep links

The portal is a single-page app with hash routes, so other parts of Snug Harbor can link straight to a view. The Mac app
appends a route to a portal address (for example `http://harbor.local/` or one of the admin API's `LanState.urls`),
and Ask citations use the map routes for places and addresses. Query values are URL-encoded and use the same formats
as the portal API.

| Route | Opens | Parameters |
|---|---|---|
| `#/library?q=&lang=&books=&offset=` | Library search results | `q`: search text. `lang`: BCP 47 language. `books`: comma-separated book ids that share a language. `offset`: the page offset. All as in `GET /library/search` |
| `#/library/read?url=&title=` | A page in the library reader | `url`: a kiwix-serve path under same-origin `/library/content/`, which may include a query and a `#fragment`; the reader refuses anything else. `title`: the heading to show (default "Library") |
| `#/maps?q=` | Maps, searching for places and addresses | `q`: search text |
| `#/maps?place=` | Maps, centred on a place with its details | `place`: the place's GERS id |
| `#/maps?lat=&lon=&zoom=&label=` | Maps, with a pin at a point | `lat`, `lon`: WGS 84 degrees. `zoom`: 0 to 22. `label`: the pin's label |
| `#/maps?bbox=&label=` | Maps, fitted to a box | `bbox`: `west,south,east,north`. `label`: a caption |
| `#/maps?group=&lat=&lon=&near=` | Maps, listing the nearest places in an emergency group | `group`: a group id from `GET /places/categories`. `lat`, `lon`: the starting point (optional; without them the portal starts from the selected place or pin, the person's location, or the middle of the map). `near`: the starting point's name, display only (default `here`) |
| `#/ask?session=&q=` | Ask | `session`: an Ask session id (`ses_…`). A session owned by another browser shows a not-here message (the API returns 404). `q`: a question to fill in; it isn't sent until the person taps Ask |
| `#/search?q=` | Search across the library, places, addresses, divisions and documents | `q`: search text |
| `#/files?q=&stores=&offset=` | Files | `q`: filter text. `stores`: a store id (`stk_…`), as `store_id` in `GET /files`. `offset`: the page offset |

Use one map form per link; if several are present, `place` wins, then `group`, `q`, `lat`/`lon` and `bbox`. Any
`#/maps` route also takes `style`, a style id from `GET /maps` (`styles[].id`). It overrides the browser's saved
style and is ignored if unknown.

For example, `http://harbor.local/#/maps?group=pharmacy&lat=42.3601&lon=-71.0589&near=Boston%20City%20Hall` lists
the nearest pharmacies to Boston City Hall.

## Validating

Lint both contracts with the repository's [`redocly.yaml`](../redocly.yaml):

```sh
npx @redocly/cli lint
```

## Generating code

The contracts point into `catalog/schema.json` with relative `$ref`s. Some generators (for example
`swift-openapi-generator`) don't follow references into other files. Bundle the contracts first:

```sh
npx @redocly/cli bundle admin portal --output build/api
```

This writes self-contained `build/api/admin.openapi.yaml` and `build/api/portal.openapi.yaml`. Generate the Go server
from both bundles, the Swift client from the admin bundle and the TypeScript client from the portal bundle.
