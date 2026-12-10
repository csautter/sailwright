"""A tiny validator for the JSON Schema subset used by the result schema.

Supported keywords: type (name or list of names), properties, required,
additionalProperties (bool or schema), propertyNames, items, enum, pattern
(``re.search``), minimum, const. ``$schema``, ``$id``, ``title`` and ``description`` are
annotations. Any other keyword is rejected so the schema cannot silently rely
on behaviour this validator does not implement.
"""

from __future__ import annotations

import json
import re
from functools import cache
from pathlib import Path
from typing import Any

SCHEMA_DIR = Path(__file__).resolve().parent / "schema"
RESULT_SCHEMA_PATH = SCHEMA_DIR / "result.schema.json"

KEYWORDS = frozenset(
    {
        "type",
        "properties",
        "required",
        "additionalProperties",
        "propertyNames",
        "items",
        "enum",
        "pattern",
        "minimum",
        "const",
    }
)
ANNOTATIONS = frozenset({"$schema", "$id", "title", "description"})


class SchemaError(Exception):
    """The schema itself uses an unsupported construct."""


def _type_ok(value: Any, name: str) -> bool:
    match name:
        case "object":
            return isinstance(value, dict)
        case "array":
            return isinstance(value, list)
        case "string":
            return isinstance(value, str)
        case "boolean":
            return isinstance(value, bool)
        case "integer":
            return isinstance(value, int) and not isinstance(value, bool)
        case "number":
            return isinstance(value, (int, float)) and not isinstance(value, bool)
        case "null":
            return value is None
    raise SchemaError(f"unsupported type {name!r}")


def _equal(a: Any, b: Any) -> bool:
    if isinstance(a, bool) or isinstance(b, bool):
        return type(a) is type(b) and a == b
    return a == b


def check_schema(schema: Any, path: str = "#") -> None:
    """Raise SchemaError if ``schema`` uses keywords outside the supported subset."""
    if not isinstance(schema, dict):
        raise SchemaError(f"{path}: schema must be an object")
    unknown = set(schema) - KEYWORDS - ANNOTATIONS
    if unknown:
        raise SchemaError(f"{path}: unsupported keywords {sorted(unknown)}")
    for name, sub in schema.get("properties", {}).items():
        check_schema(sub, f"{path}/properties/{name}")
    if isinstance(schema.get("additionalProperties"), dict):
        check_schema(schema["additionalProperties"], f"{path}/additionalProperties")
    if "propertyNames" in schema:
        check_schema(schema["propertyNames"], f"{path}/propertyNames")
    if "items" in schema:
        check_schema(schema["items"], f"{path}/items")


def validate(instance: Any, schema: dict[str, Any], path: str = "$") -> list[str]:
    """Return a list of error messages; empty when ``instance`` is valid."""
    errors: list[str] = []
    if "type" in schema:
        types = schema["type"] if isinstance(schema["type"], list) else [schema["type"]]
        if not any(_type_ok(instance, t) for t in types):
            return [f"{path}: expected type {'|'.join(types)}, got {type(instance).__name__}"]
    if "const" in schema and not _equal(instance, schema["const"]):
        errors.append(f"{path}: expected constant {schema['const']!r}")
    if "enum" in schema and not any(_equal(instance, e) for e in schema["enum"]):
        errors.append(f"{path}: {instance!r} not in {schema['enum']!r}")
    if "pattern" in schema and isinstance(instance, str) and not re.search(schema["pattern"], instance):
        errors.append(f"{path}: {instance!r} does not match {schema['pattern']!r}")
    if (
        "minimum" in schema
        and isinstance(instance, (int, float))
        and not isinstance(instance, bool)
        and instance < schema["minimum"]
    ):
        errors.append(f"{path}: {instance!r} is below minimum {schema['minimum']!r}")
    if isinstance(instance, dict):
        props = schema.get("properties", {})
        for key in schema.get("required", []):
            if key not in instance:
                errors.append(f"{path}: missing required property {key!r}")
        additional = schema.get("additionalProperties", True)
        names = schema.get("propertyNames")
        for key, value in instance.items():
            if names is not None:
                errors.extend(validate(key, names, f"{path} key {key!r}"))
            if key in props:
                errors.extend(validate(value, props[key], f"{path}.{key}"))
            elif additional is False:
                errors.append(f"{path}: unexpected property {key!r}")
            elif isinstance(additional, dict):
                errors.extend(validate(value, additional, f"{path}.{key}"))
    if isinstance(instance, list) and "items" in schema:
        for i, item in enumerate(instance):
            errors.extend(validate(item, schema["items"], f"{path}[{i}]"))
    return errors


@cache
def _load(path: str) -> dict[str, Any]:
    schema = json.loads(Path(path).read_text(encoding="utf-8"))
    check_schema(schema)
    return schema


def result_schema() -> dict[str, Any]:
    return _load(str(RESULT_SCHEMA_PATH))


def validate_result(record: Any) -> list[str]:
    return validate(record, result_schema())
