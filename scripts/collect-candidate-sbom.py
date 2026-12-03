#!/usr/bin/env python3
"""Emit scoped CycloneDX 1.6 evidence from an independently digest-pinned candidate.

Only actual linked Go modules and binaries are inventoried. No image/OS,
native probe dependency, full package dependency graph or legal clearance claim.
"""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent

def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, HERE / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

verify = load("ccp_archive_verifier", "verify-candidate.py")
licenses = load("ccp_linked_modules", "collect-release-licenses.py")

def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()

def properties(**values):
    return [{"name": "ccp:" + name, "value": str(value)}
            for name, value in sorted(values.items())]

def digest_field(value):
    return [{"alg": "SHA-256", "content": value}]

def linked_binary(build_info, name, revision, arch, go_version, sums):
    modules = licenses.dependencies(build_info, go_version)
    settings = {}
    command = None
    for line in build_info.splitlines()[1:]:
        fields = line.strip().split("\t")
        if fields[0] == "path":
            if len(fields) != 2 or command is not None:
                raise ValueError("invalid binary command identity")
            command = fields[1]
        elif fields[0] == "build":
            if len(fields) != 2:
                raise ValueError("invalid binary setting")
            key, sep, value = fields[1].partition("=")
            if not sep or key in settings:
                raise ValueError("invalid binary setting")
            settings[key] = value
    if command != "github.com/avaargsh/compute-control-panel/cmd/" + name:
        raise ValueError("unexpected binary command")
    expected = {"GOOS": "linux", "GOARCH": arch, "CGO_ENABLED": "0",
                "vcs.revision": revision, "vcs.modified": "false"}
    if any(settings.get(key) != value for key, value in expected.items()):
        raise ValueError("binary build identity mismatch")
    for (module, version), checksum in modules.items():
        if f"{module} {version} {checksum}" not in sums:
            raise ValueError("linked module missing trusted go.sum checksum")
    return modules

def collect(archive, revision, digest, artifact_id, sums):
    if not re.fullmatch(r"[1-9][0-9]*", artifact_id):
        raise ValueError("invalid artifact ID")
    if not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise ValueError("invalid archive digest")
    root_ref = "archive:" + digest
    components, edges, linked = [], [], {}
    with tempfile.TemporaryDirectory(prefix="ccp-sbom-") as temp:
        parent = Path(temp)
        _, arch, _ = verify.verify_candidate(archive, revision, parent,
                                             expected_archive_sha256=digest)
        installed = parent / archive.name.removesuffix(".tar.gz")
        info = dict(line.split("=", 1) for line in (installed / "BUILD-INFO.txt").read_text().splitlines())
        go_version = info["go_version"]
        if subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip() != go_version:
            raise ValueError("inspection toolchain mismatch")
        go_ref = "go:" + go_version
        components.append({"type": "platform", "bom-ref": go_ref, "name": "Go",
                           "version": go_version, "properties": properties(scope="linked standard library/toolchain")})
        binaries = []
        for name in sorted(licenses.BINARIES):
            file = installed / "bin" / name
            raw = subprocess.check_output(["go", "version", "-m", str(file)], text=True)
            modules = linked_binary(raw, name, revision, arch, go_version, sums)
            binary_ref = "binary:" + name
            binaries.append(binary_ref)
            components.append({"type": "application", "bom-ref": binary_ref, "name": name,
                               "version": info["version"], "hashes": digest_field(sha256(file)),
                               "properties": properties(source_sha=revision, go_version=go_version,
                                                        os="linux", arch=arch, cgo_enabled="0")})
            refs = [go_ref]
            for (module, version), checksum in sorted(modules.items()):
                module_ref = "gomod:" + module + "@" + version
                old = linked.setdefault(module_ref, (module, version, checksum))
                if old != (module, version, checksum):
                    raise ValueError("conflicting linked module checksum")
                refs.append(module_ref)
            edges.append({"ref": binary_ref, "dependsOn": sorted(refs)})
        if not linked:
            raise ValueError("no linked third-party modules")
        for module_ref, (module, version, checksum) in sorted(linked.items()):
            components.append({"type": "library", "bom-ref": module_ref, "name": module,
                               "version": version, "properties": properties(go_module_checksum=checksum)})
        # These are binary-to-linked-module relationships, not a reconstructed
        # module-to-module direct dependency graph.
        edges.insert(0, {"ref": root_ref, "dependsOn": binaries})
        return {"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
                "metadata": {"component": {"type": "file", "bom-ref": root_ref,
                    "name": archive.name, "version": info["version"], "hashes": digest_field(digest)},
                    "properties": properties(source_sha=revision, artifact_id=artifact_id,
                        scope="linked Go binaries only", graph="flattened linked modules",
                        production="false", signature_verified="false")},
                "components": components, "dependencies": edges,
                "compositions": [{"aggregate": "incomplete", "assemblies": [root_ref],
                                  "dependencies": binaries}]}, len(linked)

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--expect-source", required=True)
    parser.add_argument("--expect-digest", required=True)
    parser.add_argument("--artifact-id", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        bom, count = collect(args.archive, args.expect_source, args.expect_digest,
                             args.artifact_id, set(Path("go.sum").read_text().splitlines()))
        with args.output.open("x") as out:
            json.dump(bom, out, indent=2, sort_keys=True)
            out.write("\n")
    except (OSError, ValueError, verify.InvalidCandidate, subprocess.SubprocessError) as exc:
        parser.exit(1, f"candidate_sbom=FAIL reason={exc}\n")
    print(f"candidate_sbom=PASS source_sha={args.expect_source} archive_sha256={args.expect_digest} "
          f"artifact_id={args.artifact_id} binaries=5 modules={count} scope=linked_go production=false")

if __name__ == "__main__":
    main()
