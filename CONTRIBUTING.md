# Contributing to Snug Harbor

Thanks for helping. Snug Harbor has one maintainer, [@atiannicelli](https://github.com/atiannicelli), who reviews every
pull request. Fork the repository, make your change on a branch in your fork and open a pull request against `main`.
For anything larger than a small fix, open an issue first so we can agree on the approach before you write code.

Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md). Please don't report security
problems in public issues; see [SECURITY.md](SECURITY.md).

## Building and testing

[Build from source](README.md#build-from-source) in the README lists the prerequisites, and
[packaging/README.md](packaging/README.md) covers `make`, its variables and targets. Each part has its own build and
test instructions:

| Part | Instructions |
|---|---|
| `harbord/` | [harbord/README.md](harbord/README.md): `make test`, `make vet` and dev mode |
| `portal/` | [portal/README.md](portal/README.md): lint, typecheck, unit and end-to-end tests against the mock |
| `app/` | [app/README.md](app/README.md): `swift test`, snapshots and running against the mock |
| `api/` | [api/README.md](api/README.md): linting and bundling the contracts |

Run the tests for every part you change; CI runs all of them on each pull request. A few changes need an extra step:

- **API contracts.** After editing `api/*.yaml` or `catalog/schema.json`, lint them as [api/README.md](api/README.md)
  describes, then regenerate and commit the clients: `app/Scripts/update-openapi.sh` for the Swift client and
  `npm run gen:api` in `portal/` for the portal's types. CI fails if either is stale.
- **Dependencies.** After adding or updating a Go module, npm package or Swift package, regenerate
  `THIRD_PARTY_NOTICES.txt` as described in [packaging/README.md](packaging/README.md#third-party-notices).

## Proposing a supply

The manifest is the easiest place to start. To suggest a source without writing YAML, open a
[manifest source issue](https://github.com/atiannicelli/snug-harbor/issues/new?template=manifest_source.yml). To add it
yourself, follow [Adding or changing an item](docs/manifest.md#adding-or-changing-an-item) in docs/manifest.md. Each
item is one file in `catalog/items/` and must have:

- **A source from the original publisher** or its official mirror: `homepage`, `publisher` and the adapter's `source`
  config. Snug Harbor never re-hosts content.
- **A licence**: `licence.spdx` (an SPDX expression, or `LicenseRef-<name>`), `licence.name` and `licence.url`
  pointing at the publisher's own terms. If you aren't sure the terms allow sharing on a private network, set
  `licence.review: true` and explain in `licence.notes`.
- **An `attribution`** line, shown on the portal's Sources page.
- **`source_code`** for GPL, LGPL and AGPL software, pointing at the source for the exact version.
- **Measured sizes** (`approx_bytes`) and a schedule that matches how often the publisher updates.

Check it from the repository root before you open the pull request:

```sh
uv run scripts/validate_manifest.py
```

In the pull request, say where the item comes from and how you checked its licence and size.

## Sign-off

Snug Harbor uses the [Developer Certificate of Origin](https://developercertificate.org/). Sign off every commit to
certify that you wrote it or have the right to submit it under the project's licence:

```sh
git commit -s
```

This adds a `Signed-off-by:` line with the name and email from your Git configuration. Pull requests with commits
that aren't signed off can't be merged; `git rebase --signoff main` fixes a branch after the fact.

## Pull requests

- Keep each pull request to one change, and describe what changed and how you tested it.
- Update the docs, specs and tests that your change affects.
- CI must pass before the pull request is reviewed.

By contributing, you agree that your contributions are licensed under the [Apache License 2.0](LICENSE).
