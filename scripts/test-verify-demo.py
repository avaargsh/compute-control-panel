#!/usr/bin/env python3
import importlib.util
import json
from datetime import datetime, timezone, timedelta
from pathlib import Path
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
import unittest

spec = importlib.util.spec_from_file_location("verify_demo", Path(__file__).with_name("verify-demo.py"))
demo = importlib.util.module_from_spec(spec)
spec.loader.exec_module(demo)


def fixture(now):
    stamp = lambda dt: dt.isoformat().replace("+00:00", "Z")
    common = {"project_id": "demo-project", "source": "synthetic/demo", "observed_at": stamp(now), "expires_at": stamp(now + timedelta(seconds=90))}
    base = {"cluster_id": "demo-cluster", "resource_version": "fixture-v1"}
    items = [
        {**common, "resource": {**base, "kind": "Node", "name": "demo-cpu-01", "uid": "synthetic-node-cpu"}, "status": "AVAILABLE"},
        {**common, "resource": {**base, "kind": "Node", "name": "demo-gpu-nvidia-01", "uid": "synthetic-node-nvidia"}, "status": "AVAILABLE"},
        {**common, "resource": {**base, "kind": "Node", "name": "demo-gpu-ascend-01", "uid": "synthetic-node-ascend"}, "status": "DEGRADED", "reason_code": "NODE_UNSCHEDULABLE"},
        {**common, "resource": {**base, "kind": "NodeGPUResource", "name": "demo-gpu-nvidia-01/nvidia.com/gpu", "node_uid": "synthetic-node-nvidia"}, "status": "UNKNOWN", "reason_code": "NODE_ALLOCATABLE_NOT_FREE_CAPACITY", "reported_quantity": {"resource_name": "nvidia.com/gpu", "capacity": "4", "allocatable": "4"}},
        {**common, "resource": {**base, "kind": "NodeGPUResource", "name": "demo-gpu-ascend-01/huawei.com/Ascend910", "node_uid": "synthetic-node-ascend"}, "status": "UNKNOWN", "reason_code": "NODE_ALLOCATABLE_NOT_FREE_CAPACITY", "reported_quantity": {"resource_name": "huawei.com/Ascend910", "capacity": "8", "allocatable": "6"}},
    ]
    return {"data_mode": "demo", "generated_at": stamp(now), "items": items}


class DemoVerifyTests(unittest.TestCase):
    def setUp(self):
        self.now = datetime.now(timezone.utc)

    def test_facts_independent_of_record_order(self):
        x = fixture(self.now)
        x["items"].reverse()
        report = demo.validate_snapshot(json.dumps(x).encode(), self.now)
        self.assertEqual((report["nodes"], report["gpu_resource_reports"]), (3, 2))
        self.assertEqual(len(report["snapshot_sha256"]), 64)

    def test_rejects_wrong_mode_source_and_quantity_even_if_http_succeeds(self):
        for change, code in [
            (lambda x: x.update(data_mode="live"), "DEMO_MODE_MISMATCH"),
            (lambda x: x["items"][0].update(source="kubernetes/core/v1/node.status"), "DEMO_PROVENANCE_MISMATCH"),
            (lambda x: x["items"][4]["reported_quantity"].update(allocatable="8"), "DEMO_GPU_QUANTITY_MISMATCH"),
            (lambda x: x["items"][3].update(status="AVAILABLE"), "DEMO_GPU_EVIDENCE_MISMATCH"),
            (lambda x: x["items"].__setitem__(1, x["items"][0]), "DEMO_IDENTITY_MISMATCH"),
            (lambda x: x["items"].pop(), "DEMO_RECORD_COUNT_MISMATCH"),
            (lambda x: x.update(generated_at="2020-01-01T00:00:00Z"), "DEMO_SNAPSHOT_STALE"),
        ]:
            with self.subTest(code=code):
                x = fixture(self.now)
                change(x)
                with self.assertRaisesRegex(demo.DemoError, f"^{code}$"):
                    demo.validate_snapshot(json.dumps(x).encode(), self.now)

    def test_invalid_origin_denied_before_network(self):
        for origin in ("https://127.0.0.1:8081", "http://localhost:8081", "http://127.0.0.1:8081/path", "http://127.0.0.1:99999", "http://10.0.0.1:80", "http://127.0.0.1:8081?token=secret"):
            with self.subTest(origin=origin):
                with self.assertRaisesRegex(demo.DemoError, "^DEMO_ORIGIN_INVALID$"):
                    demo.verify(origin)

    def test_duplicate_json_key_fails(self):
        with self.assertRaisesRegex(demo.DemoError, "^DEMO_JSON_DUPLICATE_KEY$"):
            demo.validate_snapshot(b'{"data_mode":"demo","data_mode":"live"}', self.now)

    def test_loopback_http_and_no_redirect(self):
        counts = []
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass
            def do_GET(self):
                counts.append(self.path)
                if len(counts) == 1:
                    raw = json.dumps(fixture(datetime.now(timezone.utc))).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(raw)))
                    self.end_headers()
                    self.wfile.write(raw)
                else:
                    self.send_response(302)
                    self.send_header("Location", "/unexpected")
                    self.end_headers()
        with HTTPServer(("127.0.0.1", 0), Handler) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                origin = f"http://127.0.0.1:{server.server_port}"
                self.assertEqual(demo.verify(origin)["nodes"], 3)
                with self.assertRaisesRegex(demo.DemoError, "^DEMO_HTTP_STATUS_UNEXPECTED$"):
                    demo.verify(origin)
                self.assertEqual(counts, ["/api/v1/observations"] * 2)
            finally:
                server.shutdown()
                thread.join()


if __name__ == "__main__":
    unittest.main()
