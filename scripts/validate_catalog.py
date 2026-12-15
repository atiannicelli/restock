# /// script
# requires-python = ">=3.11"
# dependencies = ["jsonschema>=4.23", "pyyaml>=6", "rfc3986-validator>=0.1"]
# ///
"""Validate the Snug Harbor manifest: items, loadouts and the cross-references between them.

Run from the repository root:

    uv run scripts/validate_manifest.py
"""

from __future__ import annotations

import copy
import json
import re
import sys
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator

ROOT = Path(__file__).resolve().parent.parent
MANIFEST = ROOT / "manifest"
PHASE_ORDER = {"mvp": 0, "2": 1, "3": 2}
RESERVE_FLOOR = 20_000_000_000
MAX_STOWED_SOURCE_BYTES = 50_000_000
MAX_FORCED_SOURCE_BYTES = 250_000_000
COPYLEFT = re.compile(r"\b(A|L)?GPL-")


def merge_patch(target, patch):
    """RFC 7396 JSON Merge Patch."""
    if not isinstance(patch, dict):
        return copy.deepcopy(patch)
    result = copy.deepcopy(target) if isinstance(target, dict) else {}
    for key, value in patch.items():
        if value is None:
            result.pop(key, None)
        else:
            result[key] = merge_patch(result.get(key), value)
    return result


def when(prop: str, value, then: dict) -> dict:
    return {"if": {"properties": {prop: {"const": value}}, "required": [prop]}, "then": then}


def with_rules(schema: dict) -> dict:
    """Add the conditional rules that schema.json leaves out so code generators see plain object types."""
    schema = copy.deepcopy(schema)
    defs = schema["$defs"]
    defs["source"]["allOf"] = [
        when("adapter", adapter, {"properties": {"config": {"$ref": f"#/$defs/config-{adapter}"}}})
        for adapter in defs["adapter"]["enum"]
    ]
    defs["checksum"]["allOf"] = [when("kind", "pinned", {"required": ["value"]})]
    defs["config-http-index"]["allOf"] = [
        when("format", "html", {"required": ["link_pattern"]}),
        when("format", "json", {"required": ["items_path", "url_field"]}),
    ]
    defs["config-pmtiles-extract"]["oneOf"] = [
        {"required": ["url"], "not": {"required": ["builds_url"]}},
        {"required": ["builds_url", "download_base"], "not": {"required": ["url"]}},
    ]
    defs["catalogSchedule"]["allOf"] = [
        when("kind", "on_release", {"required": ["check_every"]}),
        when("kind", "interval", {"required": ["every"]}),
    ]
    region_param = {
        "properties": {"name": {"const": "region"}, "type": {"const": "region"}, "required": {"const": True}},
        "required": ["name", "type", "required"],
    }
    schema["allOf"] = [
        {"if": {"properties": {"source": when("adapter", "ollama-registry", {})["if"]}},
         "then": {"required": ["model"]}},
        {"if": {"properties": {"source": when("adapter", "opds-books", {})["if"]}},
         "then": {"required": ["credentials"]}},
        {"if": {"properties": {"source": {"properties": {"config": when("extent", "region", {})["if"]}}}},
         "then": {"required": ["params"], "properties": {"params": {"contains": region_param}}}},
    ]
    return schema


def load_yaml_dir(path: Path) -> dict[str, tuple[Path, dict]]:
    docs = {}
    for f in sorted(path.glob("*.yaml")):
        with f.open() as fh:
            docs[f.stem] = (f, yaml.safe_load(fh))
    return docs


def stowed_source_bytes(item: dict) -> int:
    """Bytes of the source archive stowed with the item, as the pre-flight counts them."""
    sc = item.get("source_code", {})
    size = sc.get("approx_bytes", 0)
    limit = MAX_FORCED_SOURCE_BYTES if sc.get("stores") else MAX_STOWED_SOURCE_BYTES
    return size if size <= limit else 0


def main() -> int:
    errors: list[str] = []

    def err(where: Path, msg: str) -> None:
        errors.append(f"{where.relative_to(ROOT)}: {msg}")

    item_schema = with_rules(json.loads((MANIFEST / "schema.json").read_text()))
    loadout_schema = json.loads((MANIFEST / "loadout.schema.json").read_text())
    for schema in (item_schema, loadout_schema):
        Draft202012Validator.check_schema(schema)
    fmt = Draft202012Validator.FORMAT_CHECKER
    item_validator = Draft202012Validator(item_schema, format_checker=fmt)
    loadout_validator = Draft202012Validator(loadout_schema, format_checker=fmt)

    items = load_yaml_dir(MANIFEST / "items")
    loadouts = load_yaml_dir(MANIFEST / "loadouts")
    if not items:
        err(MANIFEST / "items", "no items found")
    valid: dict[str, dict] = {}

    for stem, (path, item) in items.items():
        schema_errors = sorted(item_validator.iter_errors(item), key=lambda e: list(e.path))
        for e in schema_errors:
            err(path, f"{'/'.join(map(str, e.path)) or '<root>'}: {e.message}")
        if schema_errors:
            continue
        valid[stem] = item
        if item["id"] != stem:
            err(path, f"id '{item['id']}' does not match the file name")
        variant_ids = [v["id"] for v in item["variants"]]
        if len(set(variant_ids)) != len(variant_ids):
            err(path, "duplicate variant ids")
        if item["default_variant"] not in variant_ids:
            err(path, f"default_variant '{item['default_variant']}' is not a variant")
        for variant in item["variants"]:
            effective = copy.deepcopy(item)
            effective["source"]["config"] = merge_patch(item["source"]["config"], variant.get("source", {}))
            for e in item_validator.iter_errors(effective):
                err(path, f"variant '{variant['id']}' after merge: {'/'.join(map(str, e.path))}: {e.message}")
        if item.get("model") and item["source"]["adapter"] != "ollama-registry":
            err(path, "'model' is only for ollama-registry items")
        if item.get("hidden") and item["category"] != "runtime":
            err(path, "only runtime items may be hidden")
        if item["category"] == "runtime" and not item.get("hidden"):
            err(path, "runtime items must be hidden")
        if COPYLEFT.search(item["licence"]["spdx"]) and "source_code" not in item:
            err(path, "GPL, LGPL and AGPL items need source_code")

    for stem, item in valid.items():
        path = items[stem][0]
        for dep in item.get("requires", []):
            if dep not in valid:
                err(path, f"requires unknown or invalid item '{dep}'")
            elif PHASE_ORDER[valid[dep]["phase"]] > PHASE_ORDER[item["phase"]]:
                err(path, f"phase {item['phase']} item requires later-phase item '{dep}'")

    def visit(node: str, stack: list[str]) -> None:
        if node in stack:
            err(items[node][0], f"requires cycle: {' -> '.join(stack + [node])}")
            return
        for dep in valid.get(node, {}).get("requires", []):
            visit(dep, stack + [node])

    for stem in valid:
        visit(stem, [])

    for stem, (path, loadout) in loadouts.items():
        schema_errors = list(loadout_validator.iter_errors(loadout))
        for e in schema_errors:
            err(path, f"{'/'.join(map(str, e.path)) or '<root>'}: {e.message}")
        if schema_errors:
            continue
        if loadout["id"] != stem:
            err(path, f"id '{loadout['id']}' does not match the file name")
        total = 0
        largest = 0
        for entry in loadout["items"]:
            ref = entry["item"]
            if ref not in valid:
                err(path, f"unknown or invalid item '{ref}'")
                continue
            item = valid[ref]
            if item.get("hidden"):
                err(path, f"loadouts must not list hidden item '{ref}'")
            variant_id = entry.get("variant", item["default_variant"])
            variant = next((v for v in item["variants"] if v["id"] == variant_id), None)
            if variant is None:
                err(path, f"item '{ref}' has no variant '{variant_id}'")
                continue
            size = variant["approx_bytes"] + stowed_source_bytes(item)
            total += size
            largest = max(largest, size)
            needed = {p["name"] for p in item.get("params", []) if p["required"]}
            missing = needed - set(entry.get("params", {}))
            if missing:
                err(path, f"item '{ref}' needs params {sorted(missing)}")
            if PHASE_ORDER[item["phase"]] > PHASE_ORDER[loadout["phase"]]:
                err(path, f"phase {loadout['phase']} loadout lists later-phase item '{ref}'")
        if total > loadout["target_bytes"]:
            err(path, f"approximate total {total / 1e9:.1f} GB exceeds target_bytes {loadout['target_bytes'] / 1e9:.1f} GB")
        # Same rule as the pre-flight: stored size, plus the largest replacement in flight, plus the reserve.
        reserve = max(loadout["drive_bytes"] // 10, RESERVE_FLOOR)
        if total + largest + reserve > loadout["drive_bytes"]:
            err(path, f"needs {(total + largest + reserve) / 1e9:.1f} GB at peak, more than drive_bytes")

    for line in errors:
        print(line, file=sys.stderr)
    print(f"{len(items)} items and {len(loadouts)} loadouts checked, {len(errors)} problems")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
