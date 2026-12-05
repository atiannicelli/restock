# Restock APIs

Two OpenAPI 3.1 contracts define how the parts of Restock talk to each other. `restockd` implements both. The
menu-bar app and the portal are their only clients.

| Contract | Server | Client | Transport |
|---|---|---|---|
| [`admin.openapi.yaml`](admin.openapi.yaml) | `restockd` | SwiftUI menu-bar app | HTTP/1.1 over the Unix socket `/Library/Application Support/Restock/run/admin.sock`, base path `/v1` |
| [`portal.openapi.yaml`](portal.openapi.yaml) | `restockd` gateway | LAN web portal | HTTP on the gateway (loopback, plus the LAN when sharing is on), base path `/api/v1` |

The behaviour behind each endpoint is described in [docs/architecture.md](../docs/architecture.md). If the contract and
the architecture disagree, fix one of them in the same pull request.

## Shared conventions

Both contracts:

- use `snake_case` JSON, RFC 3339 UTC timestamps and integer byte sizes;
- prefix ids with their type and a ULID (`stk_`, `job_`, `pln_`, `alr_`, `doc_`, `rdy_`, `ses_`, `msg_`);
- return errors as RFC 9457 problem details with `type: urn:restock:problem:<code>` and the same `code`, listed in each
  contract's description;
- stream live updates as server-sent events whose `data:` lines each hold one JSON event, with a `type` discriminator;
- mark later-phase operations with `x-phase`, which return `501 not_implemented` until that phase ships;
- reference `catalog/schema.json` for catalog categories, licences, schedules and item configuration, so the catalog
  has one definition.

They differ in paging. Admin lists use cursors (`cursor` and `next_cursor`) because they change while you read them.
Portal searches are ranked result lists, so they use `limit` and `offset` with `next_offset`, which matches
kiwix-serve's own paging.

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
