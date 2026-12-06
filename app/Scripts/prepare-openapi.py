# /// script
# requires-python = ">=3.11"
# dependencies = ["pyyaml>=6"]
# ///
"""Turn the bundled admin contract into the input for swift-openapi-generator.

The contract is OpenAPI 3.1. swift-openapi-generator skips `{type: 'null'}` branches and does not understand
`prefixItems`, so this script rewrites those constructs without changing what goes over the wire:

- In responses, a nullable property becomes an optional one: the null branch or `null` enum value is dropped and the
  property is no longer required. The same applies to properties that reference a nullable component. JSON `null` and
  a missing key both decode to `nil`.
- In `*Patch` request bodies, where `null` means "reset to the default" and a missing key means "leave unchanged", a
  nullable property becomes a `oneOf` with an `ExplicitNull` branch so the app can send `null` on purpose.
- A `prefixItems` tuple of one type becomes a fixed-length array of that type.
- `enum` and `const` schemas without a `type` get one, so they become Swift enums rather than untyped values.
- `anyOf`/`oneOf` branches that only list required properties, and `allOf` entries that are only `if`/`then`
  conditions, are dropped; `restockd` still enforces them.
- Schemas bundled from the catalog schema whose names differ from an admin schema only in case (`schedule` and
  `Schedule`) are renamed with a `Catalog` prefix, so the generated Swift names don't collide.

Usage: prepare-openapi.py <bundled admin.openapi.yaml> <output openapi.yaml>
"""

import copy
import sys

import yaml

EXPLICIT_NULL = "ExplicitNull"
COMPONENT_PREFIX = "#/components/schemas/"


def null_branch(schema):
    return isinstance(schema, dict) and schema.get("type") == "null"


def strip_null(schema):
    """Return the schema without its null alternative, or None if it was not nullable."""
    if not isinstance(schema, dict):
        return None
    kind = schema.get("type")
    if isinstance(kind, list) and "null" in kind:
        result = copy.deepcopy(schema)
        rest = [t for t in kind if t != "null"]
        result["type"] = rest[0] if len(rest) == 1 else rest
        if isinstance(result.get("enum"), list):
            result["enum"] = [v for v in result["enum"] if v is not None]
        return result
    values = schema.get("enum")
    if isinstance(values, list) and None in values:
        result = copy.deepcopy(schema)
        result["enum"] = [v for v in values if v is not None]
        if "type" not in result and all(isinstance(v, str) for v in result["enum"]):
            result["type"] = "string"
        return result
    for key in ("oneOf", "anyOf"):
        branches = schema.get(key)
        if isinstance(branches, list) and any(null_branch(b) for b in branches):
            rest = [b for b in branches if not null_branch(b)]
            result = {k: copy.deepcopy(v) for k, v in schema.items() if k != key}
            if len(rest) == 1:
                only = copy.deepcopy(rest[0])
                if "$ref" in only and result:
                    result["allOf"] = [only]
                else:
                    result.update(only)
            else:
                result[key] = rest
            return result
    return None


def referenced_component(schema):
    if not isinstance(schema, dict):
        return None
    ref = schema.get("$ref")
    if ref is None and isinstance(schema.get("allOf"), list) and len(schema["allOf"]) == 1:
        ref = schema["allOf"][0].get("$ref")
    if isinstance(ref, str) and ref.startswith(COMPONENT_PREFIX):
        return ref[len(COMPONENT_PREFIX):]
    return None


def rewrite_properties(schema, patch, nullable_components):
    properties = schema.get("properties")
    if not isinstance(properties, dict):
        return
    required = schema.get("required", [])
    for name, prop in list(properties.items()):
        stripped = strip_null(prop)
        if stripped is None:
            if referenced_component(prop) not in nullable_components:
                continue
            stripped = copy.deepcopy(prop)
        if patch:
            description = stripped.pop("description", None)
            rewritten = {"oneOf": [stripped, {"$ref": COMPONENT_PREFIX + EXPLICIT_NULL}]}
            if description:
                rewritten["description"] = description
            properties[name] = rewritten
        else:
            properties[name] = stripped
        if name in required:
            required.remove(name)
    if "required" in schema and not required:
        del schema["required"]


def rewrite_tuples(schema):
    items = schema.get("prefixItems")
    if not isinstance(items, list) or not items:
        return
    kinds = {item.get("type") for item in items if isinstance(item, dict)}
    if len(kinds) != 1:
        return
    del schema["prefixItems"]
    schema["items"] = {"type": kinds.pop()}
    schema["minItems"] = len(items)
    schema["maxItems"] = len(items)


VALIDATION_ONLY_KEYS = {"required", "not", "description", "if", "then", "else"}


def drop_validation_only_branches(schema):
    """Drop branches such as `anyOf: [{required: [a]}, {required: [b]}]` or `allOf: [{if: ..., then: ...}]`.

    They only constrain which properties are present, but they hide the sibling properties from the generator, and an
    `allOf` of them becomes a struct of untyped values that can't be encoded.
    """
    if "properties" not in schema:
        return
    for key in ("anyOf", "oneOf"):
        branches = schema.get(key)
        if isinstance(branches, list) and all(isinstance(b, dict) and set(b) <= VALIDATION_ONLY_KEYS for b in branches):
            del schema[key]
    branches = schema.get("allOf")
    if isinstance(branches, list):
        kept = [b for b in branches if not (isinstance(b, dict) and set(b) <= VALIDATION_ONLY_KEYS)]
        if kept:
            schema["allOf"] = kept
        else:
            del schema["allOf"]


def infer_type(schema):
    """Give `enum` and `const` schemas the explicit `type` the generator needs to emit Swift enums."""
    if "const" in schema and "type" not in schema:
        value = schema.pop("const")
        if isinstance(value, bool):
            schema["type"] = "boolean"
        elif isinstance(value, str):
            schema["type"] = "string"
            schema["enum"] = [value]
        elif isinstance(value, int):
            schema["type"] = "integer"
        else:
            schema["const"] = value
    values = schema.get("enum")
    if isinstance(values, list) and "type" not in schema:
        if all(isinstance(v, str) for v in values):
            schema["type"] = "string"
        elif all(isinstance(v, int) and not isinstance(v, bool) for v in values):
            schema["type"] = "integer"


def rename_colliding_schemas(spec):
    schemas = spec["components"]["schemas"]
    lowered = {}
    for name in schemas:
        lowered.setdefault(name[:1].lower() + name[1:], []).append(name)
    renames = {}
    for names in lowered.values():
        for name in names:
            if len(names) > 1 and name[:1].islower():
                renames[name] = "Catalog" + name[:1].upper() + name[1:]
    if not renames:
        return
    spec["components"]["schemas"] = {renames.get(k, k): v for k, v in schemas.items()}

    def fix(node):
        if isinstance(node, dict):
            ref = node.get("$ref")
            if isinstance(ref, str) and ref.startswith(COMPONENT_PREFIX) and ref[len(COMPONENT_PREFIX):] in renames:
                node["$ref"] = COMPONENT_PREFIX + renames[ref[len(COMPONENT_PREFIX):]]
            for value in node.values():
                fix(value)
        elif isinstance(node, list):
            for value in node:
                fix(value)

    fix(spec)


def walk(node, patch, nullable_components):
    if isinstance(node, dict):
        infer_type(node)
        drop_validation_only_branches(node)
        rewrite_properties(node, patch, nullable_components)
        rewrite_tuples(node)
        for value in node.values():
            walk(value, patch, nullable_components)
    elif isinstance(node, list):
        for value in node:
            walk(value, patch, nullable_components)


def main():
    source, target = sys.argv[1], sys.argv[2]
    with open(source) as f:
        spec = yaml.safe_load(f)
    rename_colliding_schemas(spec)
    schemas = spec["components"]["schemas"]
    nullable_components = set()
    for name, schema in list(schemas.items()):
        stripped = strip_null(schema)
        if stripped is not None:
            schemas[name] = stripped
            nullable_components.add(name)
    for name, schema in schemas.items():
        walk(schema, name.endswith("Patch"), nullable_components)
    for key, value in spec.items():
        if key != "components":
            walk(value, False, nullable_components)
    for key, value in spec["components"].items():
        if key != "schemas":
            walk(value, False, nullable_components)
    schemas[EXPLICIT_NULL] = {
        "description": "Sent as JSON `null` in a patch to reset a field to its default.",
    }
    with open(target, "w") as f:
        f.write("# Generated by app/Scripts/prepare-openapi.py from api/admin.openapi.yaml. Do not edit.\n")
        yaml.safe_dump(spec, f, sort_keys=False, allow_unicode=True, width=120)


if __name__ == "__main__":
    main()
