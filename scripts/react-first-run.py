#!/usr/bin/env python3
"""Build a fresh, pinned CCP React Demo checkout; verify it and stop it."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
SHA = re.compile(r"[0-9a-f]{40}")
DEMO_URL = re.compile(rb"^CCP Demo \xe2\x80\x94 synthetic observations only: (http://127\.0\.0\.1:([0-9]{1,5}))$", re.M)


class FirstRunError(Exception):
    """Stable diagnostic code, without command output or environment values."""


def require(condition, code):
    if not condition:
        raise FirstRunError(code)


def capture(args, cwd=ROOT):
    return subprocess.run(args, cwd=cwd, check=False, text=True, capture_output=True,
                          timeout=30, env={**os.environ, "GOTOOLCHAIN": "local"})


def checked_output(args, code, cwd=ROOT):
    result = capture(args, cwd)
    require(result.returncode == 0, code)
    return result.stdout.strip()


def check_checkout(expected):
    require(SHA.fullmatch(expected) is not None, "SOURCE_SHA_INVALID")
    require(shutil.which("git") is not None, "GIT_NOT_FOUND")
    require(Path(checked_output(["git", "rev-parse", "--show-toplevel"], "CHECKOUT_REQUIRED")) == ROOT,
            "CHECKOUT_REQUIRED")
    require(checked_output(["git", "rev-parse", "HEAD"], "CHECKOUT_REQUIRED") == expected,
            "SOURCE_SHA_MISMATCH")
    require(not checked_output(["git", "status", "--porcelain", "--untracked-files=all"],
                               "CHECKOUT_STATUS_FAILED"), "CHECKOUT_NOT_CLEAN")
    # npm ci replaces node_modules; only a fresh private checkout is supported.
    for path in (ROOT / "web/node_modules", ROOT / "web/dist", ROOT / "bin"):
        require(not os.path.lexists(path), "BUILD_OUTPUT_EXISTS")


def check_environment():
    doctor = capture(["bash", "scripts/doctor.sh", "--json"])
    try:
        report = json.loads(doctor.stdout)
        checks = report["checks"]
        require(report["schema_version"] == "1.0" and report["project"] == "ccp" and
                report["target"] == "source-demo-default-port" and
                report["business_verification"] == "not_run", "DOCTOR_RESULT_INVALID")
        blocked = [c for c in checks if c["required"] and c["status"] != "pass"]
        if doctor.returncode != 0:
            # The new owned Demo uses an OS-assigned port instead of 8081.
            require(len(blocked) == 1 and blocked[0]["id"] == "listen_port" and
                    blocked[0]["code"] == "PORT_IN_USE" and
                    blocked[0].get("remediation") == {
                        "id": "select-free-loopback-port", "auto_apply": True,
                        "scope": "current_demo_instance"}, "DOCTOR_BLOCKED")
        else:
            require(not blocked and report["overall"] == "pass", "DOCTOR_RESULT_INVALID")
    except (ValueError, KeyError, TypeError) as exc:
        raise FirstRunError("DOCTOR_RESULT_INVALID") from exc
    for executable in ("node", "npm", "make"):
        require(shutil.which(executable) is not None, f"{executable.upper()}_NOT_FOUND")
    require(re.fullmatch(r"v22\.[0-9]+\.[0-9]+",
                        checked_output(["node", "--version"], "NODE_VERSION_UNKNOWN")) is not None,
            "NODE_22_REQUIRED")
    return report


def build():
    env = {**os.environ, "GOTOOLCHAIN": "local"}
    for args, cwd, code in (
        (["npm", "ci", "--no-audit", "--no-fund"], ROOT / "web", "NPM_INSTALL_FAILED"),
        (["make", "build-react"], ROOT, "REACT_BUILD_FAILED"),
    ):
        completed = subprocess.run(args, cwd=cwd, env=env, stdout=sys.stderr, stderr=sys.stderr)
        require(completed.returncode == 0, code)


def verify_and_stop(binary, result):
    # Temporary log and exact child PID are exclusively ours. Never probe or
    # terminate a preexisting service, and never bind to a public address.
    with tempfile.TemporaryFile() as log:
        process = subprocess.Popen([str(binary), "-addr", "127.0.0.1:0", "-ui-react"],
                                   cwd=ROOT, stdout=log, stderr=log)
        try:
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                require(process.poll() is None, "DEMO_START_FAILED")
                match = DEMO_URL.search(os.pread(log.fileno(), 8192, 0))
                if match:
                    require(1 <= int(match.group(2)) <= 65535, "DEMO_ORIGIN_INVALID")
                    origin = match.group(1).decode("ascii")
                    break
                time.sleep(0.05)
            else:
                raise FirstRunError("DEMO_START_TIMEOUT")
            result["business_verification"] = "not_verified"
            checked = capture([sys.executable, "-B", "scripts/verify-demo.py", "--json",
                               "--origin", origin])
            require(checked.returncode == 0, "DEMO_VERIFICATION_FAILED")
            try:
                evidence = json.loads(checked.stdout)
            except ValueError as exc:
                raise FirstRunError("DEMO_VERIFICATION_INVALID") from exc
            require(isinstance(evidence, dict) and evidence.get("overall") == "pass" and
                    evidence.get("business_verification") == "synthetic_reference_match" and
                    evidence.get("physical_gpu_verified") is False, "DEMO_VERIFICATION_INVALID")
            result.update(origin=origin, evidence=evidence,
                          business_verification="synthetic_reference_match")
        finally:
            if process.poll() is None:
                process.send_signal(signal.SIGTERM)
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
                raise FirstRunError("DEMO_STOP_TIMEOUT")
            result["owned_process_stopped"] = True
        require(process.returncode == 0, "DEMO_STOP_FAILED")


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--expect-source", required=True, help="trusted full SHA of this fresh checkout")
    args = parser.parse_args()
    result = {"schema_version": "1.0", "project": "ccp", "target": "react-source-first-run",
              "overall": "blocked", "business_verification": "not_run",
              "physical_gpu_verified": False, "production": False, "owned_process_stopped": False}
    try:
        check_checkout(args.expect_source)
        result["source_sha"] = args.expect_source
        result["doctor"] = check_environment()
        build()
        binary = ROOT / "bin/react/ccp-demo"
        version = checked_output([str(binary), "--version"], "VERSION_FAILED")
        require(f"(commit {args.expect_source}, built " in version, "VERSION_SOURCE_MISMATCH")
        result["version"] = version
        verify_and_stop(binary, result)
        result.update(overall="pass", code="REACT_FIRST_RUN_PASS",
                      business_verification="synthetic_reference_match",
                      start_command="bin/react/ccp-demo -addr 127.0.0.1:0 -ui-react")
        code = 0
    except FirstRunError as exc:
        result["code"] = str(exc)
        code = 1
    except (OSError, subprocess.TimeoutExpired):
        result["code"] = "FIRST_RUN_ENVIRONMENT_ERROR"
        code = 1
    print(json.dumps(result, separators=(",", ":")))
    return code


if __name__ == "__main__":
    sys.exit(main())
