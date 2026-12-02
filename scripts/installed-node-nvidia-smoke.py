#!/usr/bin/env python3
"""Exercise the extracted CCP Node/NVIDIA CLI using a TLS and CPU-only fixture."""
import json
import os
from pathlib import Path
import shutil
import ssl
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


UUID = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
TOKEN = "installed-node-nvidia-test-only"
CASES = {
    "stable": 2, "util-idle": 2, "util-unsupported": 2, "util-fail": 1, "util-late-fail": 1, "wrong UID": 1, "replaced": 2, "revision drift": 2,
    "deleted": 2, "denied": 2, "wrong CA": 0, "GPU mismatch": 1,
    "missing UUIDs": 0, "duplicate UUIDs": 0, "invalid UUID": 0,
    "relative probe": 0, "same collectors": 0,
    "missing probe": 0, "directory probe": 0, "nonexecutable SMI": 0,
    "symlink alias": 0, "hardlink alias": 0, "distinct symlink": 2,
}


def smoke(binary, probe, smi, revision, directory):
    cert, key = directory / "ca.pem", directory / "key.pem"
    subprocess.run(
        ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
         "-days", "1", "-subj", "/CN=installed-node-fixture",
         "-addext", "subjectAltName=IP:127.0.0.1",
         "-keyout", str(key), "-out", str(cert)],
        check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=20,
    )
    key.chmod(0o600)
    token, invalid_ca = directory / "token", directory / "invalid-ca.pem"
    token.write_text(TOKEN + "\n", encoding="utf-8")
    token.chmod(0o600)
    invalid_ca.write_text("not a certificate", encoding="utf-8")
    local_probe, local_alias = directory / "local-probe", directory / "hardlink-alias"
    shutil.copy2(probe, local_probe)
    local_alias.hardlink_to(local_probe)
    symlink_alias, smi_link = directory / "symlink-alias", directory / "smi-link"
    symlink_alias.symlink_to(probe)
    smi_link.symlink_to(smi)
    nonexecutable = directory / "nonexecutable-smi"
    shutil.copyfile(smi, nonexecutable)
    nonexecutable.chmod(0o600)
    case = ""
    calls = []

    class Fixture(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_GET(self):
            calls.append((self.path, self.headers.get("Authorization")))
            second = len(calls) == 2
            if (self.path != "/api/v1/nodes/node" or
                    self.headers.get("Authorization") != "Bearer " + TOKEN or
                    (case == "denied" and second)):
                self.send_error(403)
                return
            metadata = {
                "name": "node",
                "uid": "other-uid" if case == "wrong UID" or
                       (case == "replaced" and second) else "node-uid",
                "resourceVersion": "node/2" if case == "revision drift" and second else "node/1",
            }
            if case == "deleted" and second:
                metadata["deletionTimestamp"] = "2026-12-01T00:00:00Z"
            payload = json.dumps({"apiVersion": "v1", "kind": "Node", "metadata": metadata}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    with ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as source:
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.minimum_version = ssl.TLSVersion.TLSv1_2
        tls.load_cert_chain(cert, key)
        source.socket = tls.wrap_socket(source.socket, server_side=True)
        worker = threading.Thread(target=source.serve_forever, daemon=True)
        worker.start()
        try:
            for case, expected_reads in CASES.items():
                calls.clear()
                # Use the same already-compiled C and SMI fixtures as the
                # installed raw NVIDIA smoke. Never invoke a host GPU driver.
                env = {
                    "PATH": os.environ["PATH"], "LISTEN_ADDR": "invalid",
                    "DATABASE_URL": "not-used", "CCP_GPU_NODE_NAME": "node",
                    "CCP_GPU_NODE_UID": "node-uid", "CCP_GPU_API_SERVER": f"https://127.0.0.1:{source.server_port}",
                    "CCP_GPU_API_CA_FILE": str(invalid_ca if case == "wrong CA" else cert),
                    "CCP_GPU_API_TOKEN_FILE": str(token),
                    "CCP_NVML_PROBE": str(probe), "CCP_NVIDIA_SMI": str(smi),
                    "CCP_EXPECTED_GPU_UUIDS": UUID, "CCP_NVML_FIXTURE_MODE": case if case.startswith("util-") else "normal",
                    "CCP_SMI_FIXTURE_TOTAL": "8190" if case == "GPU mismatch" else "8192",
                }
                if case == "missing UUIDs":
                    env["CCP_EXPECTED_GPU_UUIDS"] = ""
                elif case == "duplicate UUIDs":
                    env["CCP_EXPECTED_GPU_UUIDS"] = UUID + " " + UUID
                elif case == "invalid UUID":
                    env["CCP_EXPECTED_GPU_UUIDS"] = "not-a-uuid"
                elif case == "relative probe":
                    env["CCP_NVML_PROBE"] = "nvml"
                elif case == "same collectors":
                    env["CCP_NVIDIA_SMI"] = str(probe)
                elif case == "missing probe":
                    env["CCP_NVML_PROBE"] = str(directory / "missing-probe")
                elif case == "directory probe":
                    env["CCP_NVML_PROBE"] = str(directory)
                elif case == "nonexecutable SMI":
                    env["CCP_NVIDIA_SMI"] = str(nonexecutable)
                elif case == "symlink alias":
                    env["CCP_NVIDIA_SMI"] = str(symlink_alias)
                elif case == "hardlink alias":
                    env["CCP_NVML_PROBE"] = str(local_probe)
                    env["CCP_NVIDIA_SMI"] = str(local_alias)
                elif case == "distinct symlink":
                    env["CCP_NVIDIA_SMI"] = str(smi_link)
                result = subprocess.run([str(binary), "--observe-node-nvidia"], cwd=directory,
                                        env=env, capture_output=True, text=True, timeout=35)
                assert calls == [("/api/v1/nodes/node", "Bearer " + TOKEN)] * expected_reads, case
                assert TOKEN not in result.stdout + result.stderr, case
                assert "control plane listening" not in result.stderr, case
                if case in ("stable", "distinct symlink", "util-idle", "util-unsupported"):
                    assert result.returncode == 0 and not result.stderr
                    report = json.loads(result.stdout)
                    assert report["schema"] == "ccp.node-nvidia-observation.v1"
                    assert revision in report["build"]
                    assert report["api_node_pinned"] is True and report["uuid_memory_matched"] is True
                    for flag in ("local_host_attested", "signed", "capacity_authority"):
                        assert report[flag] is False, flag
                    observation = report["node_observation"]
                    assert (observation["node_name"], observation["node_uid"],
                            observation["node_resource_version"]) == ("node", "node-uid", "node/1")
                    comparison = observation["comparison"]
                    assert comparison["nvml"]["Devices"] == [{
                        "UUID": UUID, "TotalBytes": 8589934592, "UsedBytes": 1048576,
                        "TemperatureC": 42, "VolatileUncorrectedECC": 0,
                        "GPUUtilizationPercent": None if case == "util-unsupported" else 0 if case == "util-idle" else 67,
                        "MemoryActivityPercent": None if case == "util-unsupported" else 0 if case == "util-idle" else 23,
                    }]
                    assert comparison["nvidia_smi"]["Devices"] == [{"UUID": UUID, "TotalMiB": 8192, "UsedMiB": 17}]
                else:
                    assert result.returncode == 1 and not result.stdout, case
                    assert "Node NVIDIA observation failed" in result.stderr, case
                    code = {
                        "wrong UID": "GPU_IDENTITY_BEFORE", "replaced": "GPU_IDENTITY_AFTER",
                        "revision drift": "GPU_IDENTITY_CONFLICT", "deleted": "GPU_IDENTITY_AFTER",
                        "denied": "GPU_IDENTITY_AFTER", "wrong CA": "GPU_API_CONFIG",
                        "GPU mismatch": "GPU_INVENTORY_MISMATCH",
                        "util-fail": "GPU_NVML_FAILED", "util-late-fail": "GPU_NVML_FAILED",
                    }.get(case, "GPU_LOCAL_CONFIG")
                    assert "reason_code=" + code in result.stderr and "hint=" in result.stderr, case
                    for private in (UUID, str(directory), str(probe), str(smi), "node-uid", "node/1",
                                    "node/2", "8589934592", "8190", f"127.0.0.1:{source.server_port}"):
                        assert private not in result.stderr, case
                if case in ("stable", "revision drift"):
                    calls.clear()
                    html = subprocess.run([str(binary), "--observe-node-nvidia", "--html"], env=env,
                                          capture_output=True, text=True, timeout=15)
                    assert calls == [("/api/v1/nodes/node", "Bearer " + TOKEN)] * expected_reads, case
                    for private in (TOKEN, str(directory), str(probe), str(smi),
                                    f"127.0.0.1:{source.server_port}", "control plane listening"):
                        assert private not in html.stdout + html.stderr, case
                    if case == "stable":
                        assert html.returncode == 0 and not html.stderr, case
                        for expected in (revision, UUID, "node-uid", "resourceVersion: node/1", "本机身份未证明",
                                         'value="67" aria-label="NVML GPU utilization percent"',
                                         'value="23" aria-label="NVML memory access activity percent"', "default-src 'none'"):
                            assert expected in html.stdout, expected
                        assert "<script" not in html.stdout, case
                    else:
                        assert html.returncode == 1 and not html.stdout, case
                        assert "reason_code=GPU_IDENTITY_CONFLICT" in html.stderr, case
                print(f"installed Node NVIDIA case {case}: PASS node_reads={expected_reads}")
        finally:
            source.shutdown()
            worker.join(timeout=5)
    print(f"installed_node_nvidia_consumer=PASS scenarios={len(CASES)} tls=verified cpu_fixture=true physical_gpu=false")
    print("installed_node_nvidia_utilization=PASS measured=verified zero=verified unsupported=verified failed_before_second_get=verified physical_gpu=false")
    print("installed_node_nvidia_diagnostics=PASS stages=7 redaction=verified no_partial_report=true")
    print("installed_node_nvidia_html=PASS pinned=verified revision_drift=denied offline=true physical_gpu=false")


if __name__ == "__main__":
    if len(sys.argv) != 5:
        sys.exit("usage: installed-node-nvidia-smoke.py BINARY NVML_FIXTURE SMI_FIXTURE SOURCE_SHA")
    with tempfile.TemporaryDirectory(prefix="ccp-installed-node-") as tmp:
        smoke(*(Path(arg).resolve(strict=True) for arg in sys.argv[1:4]), sys.argv[4], Path(tmp))
