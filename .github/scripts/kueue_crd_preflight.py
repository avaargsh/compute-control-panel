"""Read-only snapshot checks for the Kueue v0.21.0 CRD migration boundary.

No API calls, mutations, compatibility negotiation or upgrade authority.
"""
import argparse
import json
import sys


GROUP = "kueue.x-k8s.io"
LEGACY = "v1beta1"
TARGET = "v1beta2"
# Pinned to upstream v0.21.0 hack/migrate-to-v1beta2.sh.
MIGRATION_KINDS = frozenset((
    "cohorts", "workloadpriorityclasses", "localqueues", "clusterqueues",
    "resourceflavors", "admissionchecks", "provisioningrequestconfigs",
    "multikueueclusters", "multikueueconfigs", "topologies", "workloads",
))
# The current CCP observation, queue binding, release and JobSet readers
# request these three resources using v1beta1. This is not a live API test.
CURRENT_READER_KINDS = frozenset(("workloads", "localqueues", "clusterqueues"))
MAX_INPUT_BYTES = 64 * 1024 * 1024


def obj(value, label):
    if not isinstance(value, dict):
        raise ValueError(f"{label}: expected object")
    return value


def array(value, label):
    if not isinstance(value, list):
        raise ValueError(f"{label}: expected array")
    return value


def nonempty_string(value, label):
    if not isinstance(value, str) or not value or value != value.strip():
        raise ValueError(f"{label}: expected nonempty string")
    return value


def check_row(item, metadata, spec, plural):
    name = metadata["name"]
    uid = nonempty_string(metadata.get("uid"), f"{name} UID")
    revision = nonempty_string(metadata.get("resourceVersion"), f"{name} resourceVersion")
    versions = {}
    for entry in array(spec.get("versions"), f"{name} versions"):
        entry = obj(entry, f"{name} version")
        version = nonempty_string(entry.get("name"), f"{name} version name")
        if version in versions or type(entry.get("served")) is not bool or type(entry.get("storage")) is not bool:
            raise ValueError(f"{name}: ambiguous or malformed version")
        versions[version] = entry
    storage = [v for v, entry in versions.items() if entry["storage"]]
    served = sorted(v for v, entry in versions.items() if entry["served"])
    if len(storage) != 1 or storage[0] not in served:
        raise ValueError(f"{name}: expected exactly one served storage version")
    status = obj(item.get("status"), f"{name} status")
    stored = [nonempty_string(v, f"{name} storedVersions entry")
              for v in array(status.get("storedVersions"), f"{name} storedVersions")]
    if not stored or len(stored) != len(set(stored)) or not set(stored) <= versions.keys() or storage[0] not in stored:
        raise ValueError(f"{name}: invalid or incomplete storedVersions")
    conditions = {}
    for entry in array(status.get("conditions"), f"{name} conditions"):
        entry = obj(entry, f"{name} condition")
        kind = nonempty_string(entry.get("type"), f"{name} condition type")
        state = entry.get("status")
        if kind in conditions or state not in ("True", "False", "Unknown"):
            raise ValueError(f"{name}: ambiguous or malformed condition")
        conditions[kind] = state
    established = (conditions.get("Established") == "True"
                   and conditions.get("NamesAccepted") == "True"
                   and not metadata.get("deletionTimestamp"))
    return {
        "name": name, "plural": plural, "uid": uid, "resource_version": revision,
        "served_versions": served, "storage_version": storage[0],
        "stored_versions": sorted(stored), "established": established,
        "declared_versions": sorted(versions),
    }


def verdict(blockers):
    return {"status": "HOLD" if blockers else "CLEAR", "blockers": sorted(blockers)}


def evaluate(snapshot):
    snapshot = obj(snapshot, "snapshot")
    if (snapshot.get("apiVersion"), snapshot.get("kind")) not in (
        ("v1", "List"), ("apiextensions.k8s.io/v1", "CustomResourceDefinitionList"),
    ):
        raise ValueError("expected a complete Kubernetes CRD list")
    if obj(snapshot.get("metadata"), "list metadata").get("continue", "") != "":
        raise ValueError("paginated snapshot is incomplete")
    rows = {}
    for item in array(snapshot.get("items"), "items"):
        item = obj(item, "CRD")
        if item.get("apiVersion") != "apiextensions.k8s.io/v1" or item.get("kind") != "CustomResourceDefinition":
            raise ValueError("unexpected non-CRD item")
        spec = obj(item.get("spec"), "CRD spec")
        group = nonempty_string(spec.get("group"), "CRD group")
        metadata = obj(item.get("metadata"), "CRD metadata")
        name = nonempty_string(metadata.get("name"), "CRD name")
        plural = nonempty_string(obj(spec.get("names"), "CRD names").get("plural"), "CRD plural")
        if name != f"{plural}.{group}":
            raise ValueError("CRD name disagrees with group and plural")
        if group != GROUP:
            continue
        if plural in rows:
            raise ValueError(f"{name}: duplicate CRD")
        rows[plural] = check_row(item, metadata, spec, plural)

    storage_blockers = [f"{kind}.{GROUP}: missing CRD" for kind in MIGRATION_KINDS - rows.keys()]
    reader_blockers = [f"{kind}.{GROUP}: missing CRD" for kind in CURRENT_READER_KINDS - rows.keys()]
    for kind, row in rows.items():
        name = row["name"]
        if kind in MIGRATION_KINDS:
            if not row["established"]:
                storage_blockers.append(f"{name}: not established or deleting")
            if row["storage_version"] != TARGET or row["stored_versions"] != [TARGET]:
                storage_blockers.append(f"{name}: storage metadata is not exclusively {TARGET}")
        elif LEGACY in row["declared_versions"] or LEGACY in row["stored_versions"]:
            storage_blockers.append(f"{name}: additional CRD references {LEGACY}; review required")
        if kind in CURRENT_READER_KINDS:
            if not row["established"] or LEGACY not in row["served_versions"]:
                reader_blockers.append(f"{name}: established {LEGACY} endpoint not declared")

    return {
        "schema_version": "ccp-kueue-crd-preflight/v1",
        "target_release": "v0.21.0",
        "upgrade_approved": False,
        "checks": {
            "storage_metadata": verdict(storage_blockers),
            "current_reader_crd_served": verdict(reader_blockers),
            "target_ccp_api": verdict(["CCP default and queue binding, quota clearance, JobSet still request v1beta1; v0.21.0 removes it"]),
        },
        "crds": [rows[k] for k in sorted(rows)],
    }


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON object key")
        result[key] = value
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", required=True,
                        choices=("storage-metadata", "current-reader-crd-served", "target-ccp-api"),
                        help="exit status is scoped to this check only; never upgrade approval")
    args = parser.parse_args()
    try:
        raw = sys.stdin.buffer.read(MAX_INPUT_BYTES + 1)
        if len(raw) > MAX_INPUT_BYTES:
            raise ValueError("snapshot exceeds input limit")
        report = evaluate(json.loads(raw, object_pairs_hook=unique_object))
    except (ValueError, RecursionError, OSError):
        # Do not print raw snapshot content on malformed input.
        print("Kueue CRD preflight: invalid or incomplete snapshot; no verdict", file=sys.stderr)
        return 2
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if report["checks"][args.check.replace("-", "_")]["status"] == "CLEAR" else 1


if __name__ == "__main__":
    sys.exit(main())
