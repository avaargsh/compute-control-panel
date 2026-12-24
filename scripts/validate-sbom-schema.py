#!/usr/bin/env python3
"""Validate CCP's scoped CycloneDX 1.6 inventory using fixed local schemas."""
import argparse
import hashlib
import json
from pathlib import Path

from jsonschema import Draft7Validator, ValidationError
from referencing import Registry, Resource

SCHEMA_COMMIT = "e833d732337dd33aceb45ff1991f896796f1e5e7"
SCHEMA_DIGESTS = {
    "bom-1.6.schema.json": "18f57f7482593bad9f21b4feed09084640cbeff419d62ad5090c5ceccca5b37d",
    "spdx.schema.json": "c41917196639055e9f9670811bac23ef777732144f3ff5a2f39686f61580dbe6",
    "jsf-0.82.schema.json": "8bae002c25e723db7ee1f26afde680ae1a2b1a8f6b4b4b0fd65dc3becb090aae",
}


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key: " + key)
        result[key] = value
    return result


def reject_constant(value):
    raise ValueError("invalid JSON constant: " + value)


def decode(raw):
    return json.loads(raw, object_pairs_hook=unique_object, parse_constant=reject_constant)


def validator(schema_dir):
    schemas = {}
    resources = []
    for name, digest in SCHEMA_DIGESTS.items():
        raw = (schema_dir / name).read_bytes()
        if hashlib.sha256(raw).hexdigest() != digest:
            raise ValueError("schema digest mismatch: " + name)
        document = decode(raw)
        schemas[name] = document
        resources.append((document["$id"], Resource.from_contents(document)))
    # Referencing's default registry cannot fetch unknown schemas from a URL.
    return Draft7Validator(schemas["bom-1.6.schema.json"],
                           registry=Registry().with_resources(resources))


def validate(document, checker):
    checker.validate(document)
    if document.get("specVersion") != "1.6" or document.get("bomFormat") != "CycloneDX":
        raise ValueError("expected CycloneDX 1.6")
    # JSON Schema alone does not enforce globally unique BOM references or
    # resolve the graph. CCP emits one flat root/component inventory.
    root = document["metadata"]["component"]["bom-ref"]
    references = [root] + [component["bom-ref"] for component in document["components"]]
    known = set(references)
    if len(known) != len(references):
        raise ValueError("duplicate bom-ref")
    edges = set()
    for edge in document["dependencies"]:
        ref = edge["ref"]
        if ref in edges or ref not in known or not set(edge.get("dependsOn", [])) <= known:
            raise ValueError("duplicate or unknown dependency reference")
        edges.add(ref)
    if root not in edges:
        raise ValueError("missing root dependency reference")
    for composition in document["compositions"]:
        if composition["aggregate"] != "incomplete":
            raise ValueError("linked-Go scope must be incomplete")
        for field in ("assemblies", "dependencies"):
            if not set(composition.get(field, [])) <= known:
                raise ValueError("unknown composition reference")
    if not document["compositions"]:
        raise ValueError("missing incomplete composition")
    return len(document["components"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--schema-dir", type=Path, required=True)
    parser.add_argument("sbom", type=Path)
    args = parser.parse_args()
    try:
        raw = args.sbom.read_bytes()
        count = validate(decode(raw), validator(args.schema_dir))
    except (OSError, ValueError, KeyError, TypeError, ValidationError) as exc:
        parser.exit(1, "sbom_schema_verify=FAIL reason=" + str(exc).splitlines()[0] + "\n")
    print(f"sbom_schema_verify=PASS schema_commit={SCHEMA_COMMIT} "
          f"sbom_sha256={hashlib.sha256(raw).hexdigest()} components={count} production=false")


if __name__ == "__main__":
    main()
