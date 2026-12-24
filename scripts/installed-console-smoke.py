#!/usr/bin/env python3
"""Consumer smoke for an already verified, extracted ccp-console binary.

The HTTPS upstream is a disposable Node-list fixture, not Kubernetes.
No real cluster, GPU, administrator credential or database is used.
When CCP_TEST_CHROME is set, also exercise recovery in a real browser.
"""
import base64
import hashlib
import http.client
import http.cookies
import http.server
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time


PASSWORD = "ccp-consumer-test-only"
# Public test-only bcrypt verifier (cost 10), not a deployment credential.
VERIFIER = "$2b$10$w64uM29GvAguxtq4nQ0.MuJBL21L7TZtfweGLrB07cEnfC2.y1ag6"
TOKEN_A = "fixture-token-before"
TOKEN_B = "fixture-token-replacement"
DENIED_TOKEN = "fixture-token-denied"
UNAUTHENTICATED_TOKEN = "fixture-token-unauthenticated"
UNAVAILABLE_TOKEN = "fixture-token-unavailable"
INVALID_RESPONSE_TOKEN = "fixture-token-invalid-response"
TRUNCATED_RESPONSE_TOKEN = "fixture-token-truncated-response"
EMPTY_TOKEN = "fixture-token-empty-inventory"
OBSERVATIONS = "/api/v1/observations"
LOGIN = "/api/v1/console/login"
SESSION = "/api/v1/console/session"
LOGOUT = "/api/v1/console/logout"


def certificate(directory, name):
    cert, key = directory / (name + ".crt"), directory / (name + ".key")
    subprocess.run(
        ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
         "-days", "1", "-subj", "/CN=" + name,
         "-addext", "subjectAltName=IP:127.0.0.1",
         "-keyout", str(key), "-out", str(cert)],
        check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        timeout=20,
    )
    key.chmod(0o600)
    return cert, key


def private_write(path, value):
    # Model the atomic replacement of a locally owned projected credential.
    replacement = path.with_suffix(".new")
    replacement.write_text(value + "\n", encoding="utf-8")
    replacement.chmod(0o600)
    replacement.replace(path)


def smoke(binary, directory, upgrade_from=None):
    upstream_cert, upstream_key = certificate(directory, "upstream-fixture")
    console_cert, console_key = certificate(directory, "console-fixture")
    token, verifier = directory / "inventory.token", directory / "admin.hash"
    private_write(token, TOKEN_A)
    private_write(verifier, VERIFIER)
    calls = []
    browser_recovery = False

    class Fixture(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_GET(self):
            authorization = self.headers.get("Authorization")
            calls.append((self.path, authorization))
            if self.path != "/api/v1/nodes?limit=100":
                self.send_error(404)
                return
            if browser_recovery:
                # Advance the fixture's projected credential between real
                # reads, without adding any browser-accessible test endpoint.
                if authorization == "Bearer " + TOKEN_A:
                    private_write(token, DENIED_TOKEN)
                elif authorization == "Bearer " + DENIED_TOKEN:
                    private_write(token, TOKEN_B)
            if authorization == "Bearer " + UNAUTHENTICATED_TOKEN:
                self.send_error(401, "PRIVATE_UPSTREAM_MARKER")
                return
            if authorization == "Bearer " + UNAVAILABLE_TOKEN:
                self.send_error(503, "PRIVATE_UPSTREAM_MARKER")
                return
            if authorization == "Bearer " + INVALID_RESPONSE_TOKEN:
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"PRIVATE_UPSTREAM_MARKER")
                return
            if authorization == "Bearer " + TRUNCATED_RESPONSE_TOKEN:
                self.send_response(200)
                self.send_header("Content-Length", "128")
                self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(b"PRIVATE_UPSTREAM_MARKER")
                self.close_connection = True
                return
            if authorization == "Bearer " + EMPTY_TOKEN:
                payload = b'{"metadata":{"resourceVersion":"44"},"items":[]}'
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)
                return
            if authorization not in ("Bearer " + TOKEN_A, "Bearer " + TOKEN_B):
                self.send_error(403, "PRIVATE_UPSTREAM_MARKER")
                return
            rotated = authorization == "Bearer " + TOKEN_B
            version = "43" if rotated else "42"
            count = ("0" if browser_recovery else "1") if rotated else "2"
            payload = json.dumps({
                "metadata": {"resourceVersion": version},
                "items": [{
                    "metadata": {"name": "consumer-fixture-node", "uid": "fixture-uid",
                                 "resourceVersion": version},
                    "status": {"conditions": [{"type": "Ready", "status": "True"}],
                               "capacity": {"nvidia.com/gpu": "2"},
                               "allocatable": {"nvidia.com/gpu": count}},
                }],
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as source:
        upstream_tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        upstream_tls.minimum_version = ssl.TLSVersion.TLSv1_3
        upstream_tls.load_cert_chain(upstream_cert, upstream_key)
        source.socket = upstream_tls.wrap_socket(source.socket, server_side=True)
        worker = threading.Thread(target=source.serve_forever, daemon=True)
        worker.start()
        try:
            # The Console requires an explicit nonzero loopback port.
            with socket.socket() as reservation:
                reservation.bind(("127.0.0.1", 0))
                port = reservation.getsockname()[1]
            origin = f"https://127.0.0.1:{port}"
            args = [
                str(binary), "-addr", f"127.0.0.1:{port}", "-tls-cert", str(console_cert),
                "-tls-key", str(console_key), "-admin-user", "admin",
                "-admin-bcrypt-file", str(verifier), "-tenant", "tenant-fixture",
                "-project", "project-fixture", "-cluster", "cluster-fixture",
                "-kube-api", f"https://127.0.0.1:{source.server_port}",
                "-kube-ca", str(upstream_cert), "-kube-token-file", str(token),
                "-gpu-resources", "nvidia.com/gpu", "-ui-enable",
            ]
            env = {"PATH": os.environ["PATH"]}
            result = subprocess.run(args + ["-check-config"], cwd=directory, env=env,
                                    capture_output=True, timeout=15)
            assert result.returncode == 0, "installed configuration validation failed"
            assert b"no listener or Kubernetes request" in result.stderr
            assert not calls, "offline preflight contacted upstream"
            assert b"console HTTPS listener bound" not in result.stderr

            # Prove that first-run configuration rejects unusable local
            # credentials before binding, without echoing their contents.
            bad_token = directory / "bad.token"
            fifo = directory / "credential.fifo"
            os.mkfifo(fifo, 0o600)

            def bad_config(flag, value, diagnostic, preflight=True):
                invalid = args.copy()
                invalid[invalid.index(flag) + 1] = str(value)
                if preflight:
                    invalid.append("-check-config")
                result = subprocess.run(invalid, cwd=directory, env=env,
                                        capture_output=True, timeout=10)
                assert result.returncode == 1, "invalid local configuration accepted"
                output = result.stdout + result.stderr
                assert diagnostic in output, "missing specific local configuration diagnosis"
                assert b"console HTTPS listener bound" not in output
                assert b"fixture-sensitive-value" not in output
                assert str(value).encode() not in output
                assert not calls, "invalid local configuration contacted upstream"

            bad_config("-kube-ca", console_key, b"Kubernetes CA file")
            bad_config("-kube-ca", fifo, b"Kubernetes CA file")
            bad_config("-kube-token-file", directory / "missing.token", b"Kubernetes token file")
            bad_config("-kube-token-file", fifo, b"Kubernetes token file")
            for malformed in ("", "fixture-sensitive-value with spaces",
                              "fixture-sensitive-value\x00", "x" * 8193):
                private_write(bad_token, malformed)
                bad_config("-kube-token-file", bad_token, b"Kubernetes token file")
            private_write(bad_token, "")
            bad_config("-kube-token-file", bad_token, b"Kubernetes token file", preflight=False)
            print("installed_live_config_diagnostics=PASS preflight_negative=8 startup_negative=1"
                  " listener=none upstream_calls=0 credentials=redacted")

            # Online Node-only preflight: real HTTPS requests from the
            # installed binary, but no Console socket, session or output IDs.
            def check_node_source(value, expected, marker, count=1):
                private_write(token, value)
                before = len(calls)
                result = subprocess.run(args + ["-check-node-source"], cwd=directory, env=env,
                                        capture_output=True, timeout=15)
                output = result.stdout + result.stderr
                assert result.returncode == expected, (result.returncode, output)
                assert marker in output, "missing Node source preflight result"
                assert result.stdout == b"" and b"console HTTPS listener bound" not in output
                for secret in (value, TOKEN_A, TOKEN_B, "PRIVATE_UPSTREAM_MARKER", "consumer-fixture-node",
                               "fixture-uid", "tenant-fixture", "project-fixture", "cluster-fixture",
                               str(token), str(upstream_cert)):
                    assert secret.encode() not in output, "Node source check leaked inventory/configuration"
                assert len(calls) == before + count, "unexpected preflight request count"
                if count:
                    assert calls[-1] == ("/api/v1/nodes?limit=100", "Bearer " + value)
                return output

            with socket.socket() as occupied:
                occupied.bind(("127.0.0.1", port))
                occupied.listen(1)
                output = check_node_source(TOKEN_A, 0, b"nodes=1 gpu_reports=1")
                assert b"physical_gpu_verified=false" in output
                output = check_node_source(EMPTY_TOKEN, 0, b"nodes=0 gpu_reports=0")
                assert b"physical_gpu_verified=false" in output
                for value, marker in (
                    (DENIED_TOKEN, b"SOURCE_PERMISSION"),
                    (UNAUTHENTICATED_TOKEN, b"SOURCE_AUTHENTICATION"),
                    (UNAVAILABLE_TOKEN, b"SOURCE_UNAVAILABLE"),
                    (TRUNCATED_RESPONSE_TOKEN, b"SOURCE_UNAVAILABLE"),
                    (INVALID_RESPONSE_TOKEN, b"SOURCE_INVALID"),
                ):
                    output = check_node_source(value, 1, marker)
                    assert b"nodes=" not in output and b"gpu_reports=" not in output
                check_node_source("invalid fixture-secret with spaces", 1, b"Kubernetes token file", 0)
                output = check_node_source(TOKEN_B, 0, b"nodes=1 gpu_reports=1")
                assert b"physical_gpu_verified=false" in output
            private_write(token, TOKEN_A)
            calls.clear()
            print("installed_live_node_source_preflight=PASS success=2 empty=1 failures=6"
                  " listener=none occupied_port=accepted credentials=redacted recovery=verified physical_gpu=false")

            client_tls = ssl.create_default_context(cafile=str(console_cert))
            client_tls.minimum_version = ssl.TLSVersion.TLSv1_3

            def request(method, path, expected, cookie=None, csrf=None, body=None):
                headers = {}
                if method == "POST":
                    headers["Origin"] = origin
                if cookie:
                    headers["Cookie"] = cookie
                if csrf:
                    headers["X-CCP-CSRF"] = csrf
                if body is not None:
                    headers["Content-Type"] = "application/json"
                conn = http.client.HTTPSConnection("127.0.0.1", port, timeout=5,
                                                   context=client_tls)
                try:
                    conn.connect()
                    assert conn.sock.version() == "TLSv1.3"
                    conn.request(method, path, body=body, headers=headers)
                    response = conn.getresponse()
                    content = response.read()
                    assert response.status == expected, (
                        f"{method} {path}: expected {expected}, got {response.status}"
                    )
                    assert response.getheader("Cache-Control") == "no-store"
                    return content, response.getheader("Set-Cookie")
                finally:
                    conn.close()

            def login():
                body, header = request("POST", LOGIN, 200, body=json.dumps(
                    {"username": "admin", "password": PASSWORD}))
                assert json.loads(body)["authenticated"] is True
                cookie = http.cookies.SimpleCookie(header)["__Host-ccp_session"]
                assert cookie["secure"] and cookie["httponly"]
                assert cookie["samesite"] == "Strict" and cookie["path"] == "/"
                assert not cookie["domain"]
                return f"{cookie.key}={cookie.value}"

            def observe(cookie, version, count):
                body, _ = request("GET", OBSERVATIONS, 200, cookie=cookie)
                data = json.loads(body)
                assert data["data_mode"] == "live" and len(data["items"]) == 2
                records = {item["resource"]["kind"]: item for item in data["items"]}
                node, gpu = records["Node"], records["NodeGPUResource"]
                assert node["resource"]["name"] == "consumer-fixture-node"
                assert node["resource"]["uid"] == "fixture-uid"
                assert gpu["resource"]["node_uid"] == "fixture-uid"
                assert node["resource"]["resource_version"] == version
                assert gpu["resource"]["resource_version"] == version
                assert gpu["reported_quantity"] == {
                    "resource_name": "nvidia.com/gpu", "capacity": "2", "allocatable": count,
                }
                assert not gpu["resource"].get("uid")
                for item in (node, gpu):
                    assert item["project_id"] == "project-fixture"
                    assert item["source"] == "kubernetes/core/v1/node.status"
                    assert item["source_revision"] == version
                assert gpu["status"] == "UNKNOWN"
                assert gpu["reason_code"] == "NODE_ALLOCATABLE_NOT_FREE_CAPACITY"

            def rejected(cookie, expected, reason=None):
                body, _ = request("GET", OBSERVATIONS, expected, cookie=cookie)
                assert b"consumer-fixture-node" not in body and b'"items"' not in body
                assert b'"data_mode":"demo"' not in body
                assert TOKEN_A.encode() not in body and TOKEN_B.encode() not in body
                assert DENIED_TOKEN.encode() not in body
                assert TRUNCATED_RESPONSE_TOKEN.encode() not in body
                assert b"PRIVATE_UPSTREAM_MARKER" not in body
                if reason:
                    assert json.loads(body) == {
                        "code": "OBSERVATION_SOURCE_FAILED",
                        "message": "The observation source cannot be verified",
                        "reason_code": reason,
                    }, "incorrect or unsafe source diagnosis"
                else:
                    assert b'"reason_code"' not in body, "unauthorized caller saw source diagnosis"

            def start(command=None):
                log_path = directory / "console.log"
                with log_path.open("wb") as log:
                    process = subprocess.Popen(command if command is not None else args, cwd=directory, env=env,
                                               stdout=log, stderr=log)
                try:
                    deadline = time.monotonic() + 10
                    while time.monotonic() < deadline:
                        if process.poll() is not None:
                            raise AssertionError("installed Console exited before binding")
                        if "console HTTPS listener bound" in log_path.read_text():
                            return process
                        time.sleep(0.05)
                    raise AssertionError("installed Console did not bind within timeout")
                except BaseException:
                    stop(process)
                    raise

            def stop(process):
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
                        raise AssertionError("installed Console did not stop after SIGTERM")
                assert process.returncode == 0, "installed Console failed graceful shutdown"

            if upgrade_from is not None:
                # Both binaries are already verified in separate immutable
                # installation roots. Reuse one private credential workspace
                # and loopback origin. Do not overwrite either binary.
                previous = [str(upgrade_from), *args[1:]]
                assert upgrade_from != binary, "lifecycle needs two distinct binaries"
                old_version = subprocess.check_output([str(upgrade_from), "--version"], text=True, timeout=10)
                new_version = subprocess.check_output([str(binary), "--version"], text=True, timeout=10)
                assert old_version != new_version, "lifecycle needs distinct build identities"
                preserved = {path: path.read_bytes() for path in
                             (console_cert, console_key, verifier, upstream_cert)}
                binary_digests = {path: hashlib.sha256(path.read_bytes()).hexdigest()
                                  for path in (upgrade_from, binary)}
                calls.clear()

                def preflight(command, expected, diagnostic):
                    result = subprocess.run(command + ["-check-node-source"], cwd=directory,
                                            env=env, capture_output=True, timeout=15)
                    assert result.returncode == expected and diagnostic in result.stderr
                    assert not result.stdout and b"console HTTPS listener bound" not in result.stderr

                process = start(previous)
                try:
                    rejected(None, 401)
                    old_cookie = login()
                    observe(old_cookie, "42", "2")
                    # An invalid proposed credential must not disturb the
                    # running release or replace its approved token file.
                    proposed = directory / "proposed.token"
                    private_write(proposed, DENIED_TOKEN)
                    bad = args.copy()
                    bad[bad.index("-kube-token-file") + 1] = str(proposed)
                    preflight(bad, 1, b"SOURCE_PERMISSION")
                    assert process.poll() is None
                    observe(old_cookie, "42", "2")
                    preflight(args, 0, b"nodes=1 gpu_reports=1")
                    assert process.poll() is None
                    assert token.read_text().strip() == TOKEN_A
                finally:
                    stop(process)

                process = start()
                try:
                    before = len(calls)
                    rejected(old_cookie, 401)
                    assert len(calls) == before
                    new_cookie = login()
                    assert new_cookie != old_cookie
                    observe(new_cookie, "42", "2")
                    private_write(token, TOKEN_B)
                    observe(new_cookie, "43", "1")
                    # Rollback is preflighted too, using the same current
                    # credential, not a stale copied token.
                    preflight(previous, 0, b"nodes=1 gpu_reports=1")
                finally:
                    stop(process)

                process = start(previous)
                try:
                    before = len(calls)
                    rejected(None, 401)
                    rejected(old_cookie, 401)
                    rejected(new_cookie, 401)
                    assert len(calls) == before
                    rollback_cookie = login()
                    assert rollback_cookie not in (old_cookie, new_cookie)
                    observe(rollback_cookie, "43", "1")
                    body, _ = request("GET", SESSION, 200, cookie=rollback_cookie)
                    request("POST", LOGOUT, 204, cookie=rollback_cookie,
                            csrf=json.loads(body)["csrf_token"])
                    rejected(rollback_cookie, 401)
                finally:
                    stop(process)

                assert token.read_text().strip() == TOKEN_B
                assert all(path.read_bytes() == data for path, data in preserved.items())
                assert all(path.stat().st_mode & 0o077 == 0 for path in (token, verifier, console_key))
                assert all(hashlib.sha256(path.read_bytes()).hexdigest() == digest
                           for path, digest in binary_digests.items())
                assert calls == [
                    ("/api/v1/nodes?limit=100", "Bearer " + value)
                    for value in (TOKEN_A, DENIED_TOKEN, TOKEN_A, TOKEN_A,
                                  TOKEN_A, TOKEN_B, TOKEN_B, TOKEN_B)
                ], "unexpected upgrade/rollback upstream read sequence"
                print("installed_live_console_lifecycle=PASS upstream=fixture versions=2"
                      " failed_preflight=kept_old upgraded=verified rollback=verified"
                      " stale_sessions=denied credentials=preserved rotated_token=preserved"
                      " binaries=unchanged graceful_shutdown=verified physical_gpu=false")
                return

            process = start()
            try:
                rejected(None, 401)
                assert not calls, "anonymous read contacted upstream"
                old_cookie = login()
                observe(old_cookie, "42", "2")
                private_write(token, DENIED_TOKEN)
                rejected(old_cookie, 502, "SOURCE_PERMISSION")
                private_write(token, "invalid credential with spaces")
                before = len(calls)
                rejected(old_cookie, 502, "SOURCE_CREDENTIALS")
                assert len(calls) == before, "malformed credential contacted upstream"
                private_write(token, TOKEN_B)
                observe(old_cookie, "43", "1")
                assert len(calls) == 3
            finally:
                stop(process)

            process = start()
            try:
                rejected(old_cookie, 401)
                assert len(calls) == 3, "prior process session contacted upstream"
                cookie = login()
                assert cookie != old_cookie
                observe(cookie, "43", "1")
                body, _ = request("GET", SESSION, 200, cookie=cookie)
                identity = json.loads(body)
                assert identity["project_id"] == "project-fixture"
                assert identity["authenticated"] is True and identity["csrf_token"]
                request("POST", LOGOUT, 403, cookie=cookie)
                request("POST", LOGOUT, 204, cookie=cookie, csrf=identity["csrf_token"])
                rejected(cookie, 401)
                assert calls == [
                    ("/api/v1/nodes?limit=100", "Bearer " + value)
                    for value in (TOKEN_A, DENIED_TOKEN, TOKEN_B, TOKEN_B)
                ], "unexpected upstream request sequence"
            finally:
                stop(process)

            # The preceding recovery test already covered local credential and
            # RBAC failures. Exercise the other three diagnostic categories on
            # a separate actual process, then prove recovery with the same
            # session after restoring the initial valid token.
            before = len(calls)
            process = start()
            try:
                rejected(None, 401)
                cookie = login()
                for value, reason in (
                    (UNAUTHENTICATED_TOKEN, "SOURCE_AUTHENTICATION"),
                    (UNAVAILABLE_TOKEN, "SOURCE_UNAVAILABLE"),
                    (TRUNCATED_RESPONSE_TOKEN, "SOURCE_UNAVAILABLE"),
                    (INVALID_RESPONSE_TOKEN, "SOURCE_INVALID"),
                ):
                    private_write(token, value)
                    rejected(cookie, 502, reason)
                private_write(token, TOKEN_B)
                observe(cookie, "43", "1")
                assert calls[before:] == [
                    ("/api/v1/nodes?limit=100", "Bearer " + value)
                    for value in (UNAUTHENTICATED_TOKEN, UNAVAILABLE_TOKEN, TRUNCATED_RESPONSE_TOKEN,
                                  INVALID_RESPONSE_TOKEN, TOKEN_B)
                ]
                print("installed_live_source_diagnostics=PASS categories=5 http=502 truncated_body=unavailable"
                      " anonymous=denied redaction=verified recovery=verified")
            finally:
                stop(process)

            chrome = os.environ.get("CCP_TEST_CHROME")
            if chrome:
                # Pin only the disposable Console leaf's public key, so the
                # browser need not import CA trust or disable TLS checking.
                public_key = subprocess.run(
                    ["openssl", "x509", "-in", str(console_cert), "-pubkey", "-noout"],
                    check=True, capture_output=True, timeout=10,
                ).stdout
                der = subprocess.run(
                    ["openssl", "pkey", "-pubin", "-outform", "DER"], input=public_key,
                    check=True, capture_output=True, timeout=10,
                ).stdout
                pin = base64.b64encode(hashlib.sha256(der).digest()).decode("ascii")
                browser_script = Path(__file__).resolve().parent.parent / "cmd/ccp-console/browser_smoke.cjs"
                private_write(token, TOKEN_A)
                browser_recovery = True
                before = len(calls)
                process = start()
                try:
                    result = subprocess.run(
                        ["node", str(browser_script), chrome, origin, pin, "--installed-live"],
                        cwd=directory, capture_output=True, text=True, timeout=75,
                    )
                    print(result.stdout, end="")
                    if result.returncode:
                        print(result.stderr, file=sys.stderr, end="")
                        raise AssertionError("installed Live Chromium journey failed")
                    assert ("installed_live_chromium=PASS upstream=fixture tls=verified"
                            " rotation=verified recovery=verified logout=verified physical_gpu=false"
                            ) in result.stdout.splitlines(), "missing installed Live Chromium evidence"
                    assert ("installed_live_gpu_comparison=PASS equal=verified denial=cleared"
                            " recovery=verified drilldown=verified physical_gpu=false"
                            ) in result.stdout.splitlines(), "missing installed Live GPU comparison evidence"
                    assert ("installed_live_dashboard_tasks=PASS signed_out=hidden ready=verified"
                            " full_list=verified focus=verified physical_gpu=false"
                            ) in result.stdout.splitlines(), "missing installed Live Dashboard task evidence"
                    assert ("installed_live_session_failure_ui=PASS injected_session_http503=verified"
                            " source_hint=absent redaction=verified recovery=verified"
                            ) in result.stdout.splitlines(), "missing installed session failure UI evidence"
                    assert ("installed_live_gpu_detail_diagnostics=PASS return=verified keyboard=verified"
                            " static_commands=verified guide_expansion=verified no_implicit_read=verified mobile=320 physical_gpu=false"
                            ) in result.stdout.splitlines(), "missing installed GPU detail diagnostic journey"
                    assert ("installed_live_reported_zero=PASS detail=verified not_free_capacity=verified"
                            ) in result.stdout.splitlines(), "missing installed zero-value evidence"
                    assert ("installed_live_gpu_node_task=PASS current_owner=verified"
                            " no_implicit_read=verified mobile=verified"
                            ) in result.stdout.splitlines(), "missing installed GPU-node task evidence"
                    assert ("installed_live_gpu_reference_ui=PASS default_off=verified explicit_read=verified"
                            " mobile=verified no_counts=verified"
                            ) in result.stdout.splitlines(), "missing installed GPU reference UI evidence"
                    assert calls[before:] == [
                        ("/api/v1/nodes?limit=100", "Bearer " + value)
                        for value in (TOKEN_A, DENIED_TOKEN, TOKEN_B, TOKEN_B, TOKEN_B)
                    ], "unexpected browser upstream request sequence"
                finally:
                    stop(process)
            else:
                print("installed_live_chromium=SKIP reason=CCP_TEST_CHROME_unset")
        finally:
            source.shutdown()
            worker.join(timeout=5)
    print("installed_live_console_recovery=PASS upstream=fixture tls=verified"
          " rotation=verified malformed=denied restart_session=revoked"
          " logout=revoked upstream_calls=4 graceful_shutdown=verified physical_gpu=false")


if __name__ == "__main__":
    if len(sys.argv) not in (2, 3):
        sys.exit("usage: installed-console-smoke.py VERIFIED_CONSOLE [PREVIOUS_VERIFIED_CONSOLE]")
    with tempfile.TemporaryDirectory(prefix="ccp-installed-console-") as directory:
        previous = Path(sys.argv[2]).resolve(strict=True) if len(sys.argv) == 3 else None
        smoke(Path(sys.argv[1]).resolve(strict=True), Path(directory), previous)
