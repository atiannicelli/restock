# Security policy

## Supported versions

Restock is pre-alpha. Only the latest pre-release gets security fixes; older builds and builds from source at earlier
commits don't.

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub's private vulnerability reporting](https://github.com/atiannicelli/restock/security/advisories/new), not in a
public issue, pull request or discussion. Include what's affected, how to reproduce it, and the impact you expect.
Restock has one maintainer, so responses are best effort. Please give us a chance to release a fix before you
disclose the problem publicly; you'll be credited in the advisory unless you'd rather not be.

## Scope

These parts of Restock are in scope:

- **The LAN portal and gateway**: the web portal and everything `restockd` serves to other devices on the network,
  including stocked files, kiwix-serve pages, maps, search and Ask.
- **restock-helper**: the root helper and its XPC interface to the menu bar app.
- **Catalog signing and verification**: the minisign signatures on `catalog.json` and `regions.json`, and how
  `restockd` and the build check them.
- **Sharing**: turning LAN sharing on and off, automatic sharing on home networks, Bonjour advertising and the fixed
  LAN address.

Also in scope: the admin API on `restockd`'s Unix socket, the restock pipeline's handling of downloaded files, and the
release and catalog publishing workflows.

Out of scope: problems in the content Restock stocks or in upstream software it runs, such as kiwix-serve or Ollama,
unless Restock's integration makes them worse. Please report those to their publishers.
