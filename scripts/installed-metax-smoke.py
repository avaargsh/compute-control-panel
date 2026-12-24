#!/usr/bin/env python3
"""Exercise the installed MetaX list-only CLI using CPU fixtures, never hardware."""
import json
import os
import pathlib
import subprocess
import sys
import tempfile


FIXTURE = (
    "mx-smi version: 2.3.1\n"
    "GPU#100 MXC500 PF 0000:03:00.0 Available\n"
    "GPU#0 MXC500 VF 0000:03:00.1 Available "
    "(UUID: GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb)\n"
)


def main():
    binary = pathlib.Path(sys.argv[1]).resolve(strict=True)
    revision = sys.argv[2]
    with tempfile.TemporaryDirectory(prefix="ccp-metax-installed-") as directory:
        work = pathlib.Path(directory)
        fixture = work / "mx-smi"
        env = {"PATH": os.defpath, "LANG": "C", "LISTEN_ADDR": "invalid",
               "DATABASE_URL": "not-used", "CCP_METAX_SMI": str(fixture)}

        def invoke(*args):
            return subprocess.run([str(binary), *args], cwd=work, env=env,
                                  capture_output=True, text=True, timeout=15)

        def write(raw=FIXTURE, suffix=""):
            fixture.write_text("#!/bin/sh\n"
                               "test \"$#\" = 1 && test \"$1\" = '-L' || exit 2\n"
                               "printf '%s' '" + raw + "'\n" + suffix,
                               encoding="utf-8")
            fixture.chmod(0o700)

        def require(condition, message):
            if not condition:
                raise SystemExit(message)

        write()
        version = invoke("--version")
        require(version.returncode == 0 and not version.stderr and
                f"(commit {revision}, built " in version.stdout,
                "installed build identity mismatch")
        observed = invoke("--observe-metax")
        require(observed.returncode == 0 and not observed.stderr,
                "installed MetaX observation failed")
        report = json.loads(observed.stdout)
        require(report["schema"] == "ccp.metax-capabilities.v0" and
                report["build"] == version.stdout.rstrip("\n"), "report identity mismatch")
        for field in ("api_node_pinned", "local_host_attested", "hardware_verified",
                      "signed", "capacity_authority", "inventory_completeness_verified"):
            require(report[field] is False, "unexpected authority: " + field)
        caps = report["capabilities"]
        require(caps["schema"] == "ccp-accelerator-capability-observation-v0" and
                caps["vendor"] == "metax" and caps["authority"] == "UNSIGNED_LOCAL" and
                caps["source"] == "mx-smi/-L" and caps["source_version"] == "2.3.1",
                "unexpected capability identity")
        require(caps["devices"] == [
            {"identity": {"vendor": "metax", "uuid": "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"},
             "model": "MXC500", "pci_bdf": "0000:03:00.1", "function": "VF"},
            {"model": "MXC500", "pci_bdf": "0000:03:00.0", "function": "PF"},
        ], "unexpected or inferred device attributes")

        def denied(args, code, reason):
            result = invoke(*args)
            require(result.returncode == code and not result.stdout and
                    reason in result.stderr and str(work) not in result.stderr and
                    "control plane listening" not in result.stderr,
                    "unexpected denial result: " + reason)

        write(FIXTURE.replace("2.3.1", "9.9.9"))
        denied(["--observe-metax"], 1, "reason_code=GPU_METAX_SMI_FAILED")
        write(FIXTURE + "GPU#1 MXC500 VF 0000:03:00.1 Available "
              "(UUID: GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb)\n")
        denied(["--observe-metax"], 1, "reason_code=GPU_METAX_SMI_FAILED")
        write(suffix="echo fixture-warning >&2\n")
        denied(["--observe-metax"], 1, "reason_code=GPU_METAX_SMI_FAILED")
        write(suffix="exit 3\n")
        denied(["--observe-metax"], 1, "reason_code=GPU_METAX_SMI_FAILED")
        write()
        denied(["--observe-metax", "--html"], 2, "unsupported arguments")
        # No API endpoint, credentials or expected bindings are inherited.
        denied(["--observe-node-metax"], 1, "reason_code=GPU_METAX_CONFIG")
        print("installed_metax_observation=PASS cases=7 cpu_fixture=true "
              "identity=verified unknown_memory=preserved unsigned=true "
              "physical_gpu=false capacity_authority=false node_binding_missing=denied")


if __name__ == "__main__":
    main()
