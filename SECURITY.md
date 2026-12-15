# Security policy

## Supported versions

Snug Harbor is pre-alpha. Only the latest pre-release gets security fixes; older builds and builds from source at earlier
commits don't.

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub's private vulnerability reporting](https://github.com/atiannicelli/snug-harbor/security/advisories/new), not in a
public issue, pull request or discussion. Include what's affected, how to reproduce it, and the impact you expect.
Snug Harbor has one maintainer, so responses are best effort. Please give us a chance to release a fix before you
disclose the problem publicly; you'll be credited in the advisory unless you'd rather not be.

## Scope

These parts of Snug Harbor are in scope:

- **The LAN portal and gateway**: the web portal and everything `harbord` serves to other devices on the network,
  including stowed files, kiwix-serve pages, maps, search and Ask.
- **harbor-helper**: the root helper and its XPC interface to the menu bar app.
- **Manifest signing and verification**: the minisign signatures on `catalog.json` and `regions.json`, and how
  `harbord` and the build check them.
- **Sharing**: turning LAN sharing on and off, automatic sharing on home networks, Bonjour advertising and the fixed
  LAN address.

Also in scope: the admin API on `harbord`'s Unix socket, the resupply pipeline's handling of downloaded files, and the
release and manifest publishing workflows.

Out of scope: problems in the content Snug Harbor stows or in upstream software it runs, such as kiwix-serve or Ollama,
unless Snug Harbor's integration makes them worse. Please report those to their publishers.
