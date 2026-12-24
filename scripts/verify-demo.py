#!/usr/bin/env python3
"""Read-only machine-verifiable CCP synthetic Demo check; no install or writes."""

import argparse
from datetime import datetime, timezone, timedelta
import hashlib
import http.client
import json
import re
import sys

MAX_BODY = 64 * 1024
ORIGIN = re.compile(r"http://127\.0\.0\.1:([1-9][0-9]{0,4})\Z")
STAMP = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z\Z")

# Independent public Demo acceptance facts (not read from running code or from
# the response). Extend only when the documented synthetic scenario changes.
NODES = {
    "demo-cpu-01": ("synthetic-node-cpu", "AVAILABLE", None),
    "demo-gpu-nvidia-01": ("synthetic-node-nvidia", "AVAILABLE", None),
    "demo-gpu-ascend-01": ("synthetic-node-ascend", "DEGRADED", "NODE_UNSCHEDULABLE"),
}
REPORTS = {
    "demo-gpu-nvidia-01/nvidia.com/gpu": ("synthetic-node-nvidia", "nvidia.com/gpu", "4", "4"),
    "demo-gpu-ascend-01/huawei.com/Ascend910": ("synthetic-node-ascend", "huawei.com/Ascend910", "8", "6"),
}


class DemoError(Exception):
    """Fixed diagnostic code, never untrusted response text."""


def require(condition, code):
    if not condition:
        raise DemoError(code)


def parse_time(value):
    require(isinstance(value, str) and STAMP.fullmatch(value), "DEMO_TIME_INVALID")
    try:
        return datetime.fromisoformat(value[:-1] + "+00:00")
    except ValueError as exc:
        raise DemoError("DEMO_TIME_INVALID") from exc


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "DEMO_JSON_DUPLICATE_KEY")
        result[key] = value
    return result


def validate_snapshot(raw, now):
    try:
        payload = json.loads(raw, object_pairs_hook=unique_object)
    except (ValueError, UnicodeError, RecursionError) as exc:
        raise DemoError("DEMO_JSON_INVALID") from exc
    require(isinstance(payload, dict) and payload.get("data_mode") == "demo", "DEMO_MODE_MISMATCH")
    generated = parse_time(payload.get("generated_at"))
    require(now - timedelta(seconds=30) <= generated <= now + timedelta(seconds=5), "DEMO_SNAPSHOT_STALE")
    items = payload.get("items")
    require(isinstance(items, list) and len(items) == len(NODES) + len(REPORTS), "DEMO_RECORD_COUNT_MISMATCH")
    seen = set()
    for item in items:
        require(isinstance(item, dict) and item.get("source") == "synthetic/demo" and item.get("project_id") == "demo-project", "DEMO_PROVENANCE_MISMATCH")
        resource = item.get("resource")
        require(isinstance(resource, dict) and resource.get("cluster_id") == "demo-cluster" and resource.get("resource_version") == "fixture-v1", "DEMO_IDENTITY_MISMATCH")
        kind, name = resource.get("kind"), resource.get("name")
        require(isinstance(kind, str) and isinstance(name, str) and (kind, name) not in seen, "DEMO_IDENTITY_MISMATCH")
        seen.add((kind, name))
        observed = parse_time(item.get("observed_at"))
        expires = parse_time(item.get("expires_at"))
        require(observed <= generated < expires and now < expires, "DEMO_OBSERVATION_STALE")
        if kind == "Node":
            require(name in NODES, "DEMO_IDENTITY_MISMATCH")
            uid, status, reason = NODES[name]
            require(resource.get("uid") == uid and item.get("status") == status and item.get("reason_code") == reason and item.get("reported_quantity") is None, "DEMO_NODE_FACT_MISMATCH")
        elif kind == "NodeGPUResource":
            require(name in REPORTS, "DEMO_IDENTITY_MISMATCH")
            owner, resource_name, capacity, allocatable = REPORTS[name]
            require(resource.get("node_uid") == owner and item.get("status") == "UNKNOWN" and item.get("reason_code") == "NODE_ALLOCATABLE_NOT_FREE_CAPACITY", "DEMO_GPU_EVIDENCE_MISMATCH")
            require(item.get("reported_quantity") == {"resource_name": resource_name, "capacity": capacity, "allocatable": allocatable}, "DEMO_GPU_QUANTITY_MISMATCH")
        else:
            raise DemoError("DEMO_IDENTITY_MISMATCH")
    require(seen == {("Node", n) for n in NODES} | {("NodeGPUResource", n) for n in REPORTS}, "DEMO_IDENTITY_MISMATCH")
    return {"nodes": len(NODES), "gpu_resource_reports": len(REPORTS), "snapshot_sha256": hashlib.sha256(raw).hexdigest()}


def verify(origin):
    match = ORIGIN.fullmatch(origin)
    require(match is not None and 1 <= int(match.group(1)) <= 65535, "DEMO_ORIGIN_INVALID")
    # http.client does not follow redirects or environment HTTP proxies. This
    # verifier never sends credentials, cookies, payloads, or non-GET requests.
    conn = http.client.HTTPConnection("127.0.0.1", int(match.group(1)), timeout=3)
    try:
        conn.request("GET", "/api/v1/observations", headers={"Accept": "application/json", "Cache-Control": "no-store"})
        response = conn.getresponse()
        require(response.status == 200, "DEMO_HTTP_STATUS_UNEXPECTED")
        require(response.getheader("Content-Type", "").split(";", 1)[0].strip().lower() == "application/json", "DEMO_RESPONSE_NOT_JSON")
        raw = response.read(MAX_BODY + 1)
        require(len(raw) <= MAX_BODY, "DEMO_RESPONSE_TOO_LARGE")
    except (OSError, http.client.HTTPException) as exc:
        raise DemoError("DEMO_TRANSPORT_FAILED") from exc
    finally:
        conn.close()
    return validate_snapshot(raw, datetime.now(timezone.utc))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--origin", required=True, help="exact http://127.0.0.1:<port> of the user's authorized Demo instance")
    parser.add_argument("--json", action="store_true", help="emit JSON (default)")
    args = parser.parse_args()
    result = {"schema_version": "1.0", "project": "ccp", "target": "synthetic-demo", "physical_gpu_verified": False}
    try:
        evidence = verify(args.origin)
        result.update(overall="pass", checks=[{"id": "demo_snapshot", "status": "pass", "code": "DEMO_EXPECTED_FACTS_MATCH"}],
                      business_verification="synthetic_reference_match", evidence=evidence)
        code = 0
    except DemoError as exc:
        result.update(overall="blocked", checks=[{"id": "demo_snapshot", "status": "fail", "code": str(exc)}],
                      business_verification="not_verified")
        code = 1
    print(json.dumps(result, separators=(",", ":")))
    return code


if __name__ == "__main__":
    sys.exit(main())
