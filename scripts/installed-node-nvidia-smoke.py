#!/usr/bin/env python3
"""Exercise the extracted CCP Node/NVIDIA CLI using a TLS and CPU-only fixture."""
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


UUID = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
TOKEN = "installed-node-nvidia-test-only"
ROTATED_TOKEN = "installed-node-nvidia-rotated-test-only"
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
            later = len(calls) > 2
            expected_token = ROTATED_TOKEN if case == "series rotate" and later else TOKEN
            if (self.path != "/api/v1/nodes/node" or
                    self.headers.get("Authorization") != "Bearer " + expected_token or
                    (case == "denied" and second)):
                self.send_error(403)
                return
            metadata = {
                "name": "node",
                "uid": "other-uid" if case == "wrong UID" or
                       (case == "replaced" and second) or
                       (case == "series replaced" and later) else "node-uid",
                "resourceVersion": "node/2" if (case == "revision drift" and second) or
                                   (case == "series rotate" and later) else "node/1",
            }
            if case == "deleted" and second:
                metadata["deletionTimestamp"] = "2026-12-01T00:00:00Z"
            payload = json.dumps({"apiVersion": "v1", "kind": "Node", "metadata": metadata}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            if case == "series rotate" and second:
                # The next process must reread the protected token file.
                next_token = directory / "next-token"
                next_token.write_text(ROTATED_TOKEN + "\n", encoding="utf-8")
                next_token.chmod(0o600)
                next_token.replace(token)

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

            # Verify finite, independently published series from the extracted
            # saver against the same TLS identity bracket used by one-shots.
            saver = binary.parent.parent / "scripts/save-gpu-observation.sh"
            root = directory / "private series"
            root.mkdir(mode=0o700)
            env["CCP_NVIDIA_SMI"] = str(smi)
            env["CCP_NVML_PROBE"] = str(probe)
            env["CCP_NVML_FIXTURE_MODE"] = "normal"
            shared = directory / "shared series"
            shared.mkdir(mode=0o755)

            def safe_logs(stdout, stderr):
                for private in (TOKEN, ROTATED_TOKEN, UUID, str(directory), str(probe),
                                str(smi), "node-uid", "node/1", "node/2",
                                f"127.0.0.1:{source.server_port}"):
                    assert private not in stdout + stderr, private

            def command(count, delay, parent=root, mode="--observe-node-nvidia"):
                return [str(saver), mode, "--series", str(count), str(delay), str(parent)]

            def new_run(before):
                runs = set(root.iterdir()) - before
                assert len(runs) == 1, runs
                run = runs.pop()
                assert run.is_dir() and stat.S_IMODE(run.stat().st_mode) == 0o700
                return run

            def check_run(run, count, delay, saved, complete, mode="--observe-node-nvidia"):
                expected = {"plan.txt"} | {f"{i:04d}.json" for i in range(1, saved + 1)}
                if complete:
                    expected.add("complete.txt")
                assert {p.name for p in run.iterdir()} == expected
                for p in run.iterdir():
                    assert stat.S_IMODE(p.stat().st_mode) == 0o600, p.name
                plan = f"schema=ccp.gpu-observation-series.v1\nmode={mode}\ncount={count}\ndelay_seconds={delay}\n"
                assert (run / "plan.txt").read_text() == plan
                if complete:
                    assert (run / "complete.txt").read_text() == plan
                reports = [json.loads((run / f"{i:04d}.json").read_text()) for i in range(1, saved + 1)]
                for report in reports:
                    assert revision in report["build"]
                    assert report["signed"] is False and report["capacity_authority"] is False
                    if mode == "--observe-node-nvidia":
                        assert report["schema"] == "ccp.node-nvidia-observation.v1"
                        assert report["api_node_pinned"] is True and report["local_host_attested"] is False
                        assert report["node_observation"]["node_uid"] == "node-uid"
                        assert report["node_observation"]["comparison"]["nvml"]["Devices"][0]["UUID"] == UUID
                    else:
                        assert report["schema"] == "ccp.nvidia-observation.v1"
                return reports

            case = "series rotate"
            calls.clear()
            before = set(root.iterdir())
            result = subprocess.run(command(2, 1), env=env, capture_output=True, text=True, timeout=15)
            assert result.returncode == 0 and not result.stderr, result.stderr
            safe_logs(result.stdout, result.stderr)
            assert "gpu_observation_series=PASS" in result.stdout and "saved=2 requested=2" in result.stdout
            run = new_run(before)
            reports = check_run(run, 2, 1, 2, True)
            assert [r["node_observation"]["node_resource_version"] for r in reports] == ["node/1", "node/2"]
            assert calls == [("/api/v1/nodes/node", "Bearer " + value)
                             for value in (TOKEN, TOKEN, ROTATED_TOKEN, ROTATED_TOKEN)]
            original = {p.name: p.read_bytes() for p in run.iterdir()}
            token.write_text(TOKEN + "\n", encoding="utf-8")

            case = "series replaced"
            calls.clear()
            before = set(root.iterdir())
            result = subprocess.run(command(3, 1), env=env, capture_output=True, text=True, timeout=15)
            assert result.returncode == 1
            safe_logs(result.stdout, result.stderr)
            assert "reason_code=GPU_IDENTITY_BEFORE" in result.stderr
            assert "gpu_observation_series=FAIL" in result.stderr and "saved=1 requested=3 failed_sample=0002" in result.stderr
            assert "gpu_observation_series=PASS" not in result.stdout
            check_run(new_run(before), 3, 1, 1, False)
            assert calls == [("/api/v1/nodes/node", "Bearer " + TOKEN)] * 3
            assert {p.name: p.read_bytes() for p in run.iterdir()} == original

            case = "stable"
            calls.clear()
            for count, delay in ((0, 1), (121, 1), (1, 0), (1, 3601), ("01", 1), (1, "1.5")):
                before = set(root.iterdir())
                result = subprocess.run(command(count, delay), env=env, capture_output=True, text=True, timeout=5)
                assert result.returncode == 2 and not result.stdout
                assert set(root.iterdir()) == before
                safe_logs(result.stdout, result.stderr)
            result = subprocess.run(command(1, 1, shared), env=env, capture_output=True, text=True, timeout=5)
            assert result.returncode == 1 and not result.stdout and not list(shared.iterdir())
            assert not calls

            # A finite single-sample run can be used by an external timer.
            # Separate runs under one root have independent names and bytes.
            for _ in range(2):
                before = set(root.iterdir())
                result = subprocess.run(command(1, 60, mode="--observe-nvidia"), env=env,
                                        capture_output=True, text=True, timeout=10)
                assert result.returncode == 0 and not result.stderr and "gpu_observation_series=PASS" in result.stdout
                check_run(new_run(before), 1, 60, 1, True, "--observe-nvidia")
                safe_logs(result.stdout, result.stderr)
            assert not calls and {p.name: p.read_bytes() for p in run.iterdir()} == original

            # Interrupt only the series parent while waiting for the next
            # sample. The delay child must be reaped promptly; completed
            # observations survive, and there is no completion marker.
            before = set(root.iterdir())
            with subprocess.Popen(command(2, 30), env=env, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True, start_new_session=True) as process:
                try:
                    deadline = time.monotonic() + 8
                    while time.monotonic() < deadline:
                        new = set(root.iterdir()) - before
                        if len(new) == 1 and (next(iter(new)) / "0001.json").is_file():
                            break
                        assert process.poll() is None
                        time.sleep(0.02)
                    else:
                        raise AssertionError("series did not publish first sample")
                    # Let the parent enter the inter-sample delay.
                    time.sleep(0.1)
                    process.send_signal(signal.SIGTERM)
                    stdout, stderr = process.communicate(timeout=5)
                finally:
                    if process.poll() is None:
                        os.killpg(process.pid, signal.SIGKILL)
                        process.communicate(timeout=5)
                assert process.returncode == 143
                safe_logs(stdout, stderr)
                assert "gpu_observation_series=INTERRUPTED" in stderr and "saved=1 requested=2" in stderr
                assert "gpu_observation_series=PASS" not in stdout
            check_run(new_run(before), 2, 30, 1, False)
            assert calls == [("/api/v1/nodes/node", "Bearer " + TOKEN)] * 2
            print("installed_node_observation_series=PASS samples=serial token_rotation=verified revision_change=verified identity_replacement=denied interruption=verified private=true prior_reports=preserved physical_gpu=false")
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
