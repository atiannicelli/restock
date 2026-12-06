# /// script
# requires-python = ">=3.11"
# dependencies = ["pyyaml>=6"]
# ///
"""Build an unsigned catalog.json from catalog/items/*.yaml and catalog/kits/*.yaml.

Releases and the published catalog use `restockd catalog build`, which signs (see publish_catalog.sh). This builder
writes the same shape without needing Go, for the app's mock fixtures and for local app builds without restockd:

    uv run packaging/catalog/build_catalog.py --out build/catalog/v1

The version is the UTC build time (for example 20261204T101500Z). Pass --version to pin it, which the mock fixtures do
so that rebuilding them gives the same bytes.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
CATALOG = ROOT / "catalog"


def load(directory: Path) -> list[dict]:
    documents = []
    for path in sorted(directory.glob("*.yaml")):
        with path.open() as handle:
            document = yaml.safe_load(handle)
        if document.get("id") != path.stem:
            sys.exit(f"{path}: id {document.get('id')!r} doesn't match the file name")
        documents.append(document)
    return documents


def commit() -> str | None:
    if sha := os.environ.get("GITHUB_SHA"):
        return sha
    try:
        return subprocess.run(
            ["git", "-C", str(ROOT), "rev-parse", "HEAD"], check=True, capture_output=True, text=True
        ).stdout.strip()
    except (OSError, subprocess.CalledProcessError):
        return None


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", type=Path, required=True, help="directory to write catalog.json into")
    parser.add_argument("--version", help="catalog version, YYYYMMDDTHHMMSSZ (default: now)")
    parser.add_argument("--commit", help="commit to record (default: GITHUB_SHA or git HEAD)")
    args = parser.parse_args()

    if args.version:
        built_at = dt.datetime.strptime(args.version, "%Y%m%dT%H%M%SZ").replace(tzinfo=dt.UTC)
    else:
        built_at = dt.datetime.now(dt.UTC).replace(microsecond=0)
    catalog = {
        "schema_version": 1,
        "version": built_at.strftime("%Y%m%dT%H%M%SZ"),
        "built_at": built_at.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "commit": args.commit or commit(),
        "items": load(CATALOG / "items"),
        "kits": load(CATALOG / "kits"),
    }
    if catalog["commit"] is None:
        del catalog["commit"]

    args.out.mkdir(parents=True, exist_ok=True)
    target = args.out / "catalog.json"
    # Dates in YAML (none today) would load as date objects; str() keeps them as ISO 8601.
    target.write_text(json.dumps(catalog, indent=1, sort_keys=False, ensure_ascii=False, default=str) + "\n")
    print(f"wrote {target}: {len(catalog['items'])} items, {len(catalog['kits'])} kits, version {catalog['version']}")


if __name__ == "__main__":
    main()
