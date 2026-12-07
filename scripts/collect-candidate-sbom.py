#!/usr/bin/env python3
"""Emit scoped CycloneDX 1.6 evidence from candidate archives and release trees.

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
from urllib.parse import quote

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

def linked_binary(build_info, name, revision, arch, go_version, sums, *,
                  source_archive=False, expected_tags=None):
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
    expected = {"GOOS": "linux", "GOARCH": arch, "CGO_ENABLED": "0"}
    if source_archive:
        # Docker builds use git archive, -buildvcs=false and independently
        # verified image label/version; never weaken the native bundle check.
        if any(key == "vcs" or key.startswith("vcs.") for key in settings):
            raise ValueError("unexpected VCS metadata in source-archive image")
    else:
        expected.update({"vcs.revision": revision, "vcs.modified": "false"})
    if expected_tags is not None:
        expected["-tags"] = expected_tags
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
    with tempfile.TemporaryDirectory(prefix="ccp-sbom-") as temp:
        parent = Path(temp)
        _, arch, _ = verify.verify_candidate(archive, revision, parent,
                                             expected_archive_sha256=digest)
        installed = parent / archive.name.removesuffix(".tar.gz")
        root = {"type": "file", "bom-ref": "archive:" + digest,
                "name": archive.name, "version": "candidate-" + revision,
                "hashes": digest_field(digest)}
        return collect_tree(installed, revision, arch, sums, root,
                            artifact_id=artifact_id, signature_verified="false")


def collect_release(installed, revision, version, sums):
    if not re.fullmatch(r"[0-9a-f]{40}", revision) or not re.fullmatch(verify.SEMVER, version):
        raise ValueError("invalid release identity")
    info = verify.read_build_info(installed / "BUILD-INFO.txt")
    arch = info["arch"]
    if not re.fullmatch(r"[a-z0-9]+", arch):
        raise ValueError("invalid release architecture")
    # An embedded inventory cannot hash its containing archive. The archive
    # checksum manifest and detached signature bind these bytes instead.
    root = {"type": "application", "bom-ref": "release:" + revision + ":" + version,
            "name": "compute-control-panel", "version": version}
    return collect_tree(installed, revision, arch, sums, root)


def collect_tree(installed, revision, arch, sums, root, *,
                 binary_names=licenses.BINARIES, source_archive=False, expected_tags=None,
                 scope="linked Go binaries only", **binding):
    components, edges, linked = [], [], {}
    info = verify.read_build_info(installed / "BUILD-INFO.txt")
    if any(info.get(key) != value for key, value in {
            "source_sha": revision, "version": root["version"], "os": "linux",
            "arch": arch, "cgo_enabled": "0", "production": "false"}.items()):
        raise ValueError("SBOM build identity mismatch")
    go_version = info["go_version"]
    if subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip() != go_version:
        raise ValueError("inspection toolchain mismatch")
    go_ref = "go:" + go_version
    components.append({"type": "platform", "bom-ref": go_ref, "name": "Go",
                       "version": go_version, "properties": properties(scope="linked standard library/toolchain")})
    binaries = []
    for name in sorted(binary_names):
        file = installed / "bin" / name
        if file.is_symlink() or not file.is_file():
            raise ValueError("missing built binary: " + name)
        raw = subprocess.check_output(["go", "version", "-m", str(file)], text=True)
        modules = linked_binary(raw, name, revision, arch, go_version, sums,
                                source_archive=source_archive, expected_tags=expected_tags)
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
        purl = "pkg:golang/" + quote(module, safe="/") + "@" + quote(version, safe="")
        components.append({"type": "library", "bom-ref": module_ref, "name": module,
                           "version": version, "purl": purl, "properties": properties(go_module_checksum=checksum)})
    # These are binary-to-linked-module relationships, not a reconstructed
    # module-to-module direct dependency graph.
    root_ref = root["bom-ref"]
    edges.insert(0, {"ref": root_ref, "dependsOn": binaries})
    return {"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
            "metadata": {"component": root,
                "properties": properties(source_sha=revision,
                    scope=scope, graph="flattened linked modules",
                    production="false", **binding)},
            "components": components, "dependencies": edges,
            "compositions": [{"aggregate": "incomplete", "assemblies": [root_ref],
                              "dependencies": binaries}]}, len(linked)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--archive", type=Path)
    group.add_argument("--release-tree", type=Path)
    parser.add_argument("--expect-source", required=True)
    parser.add_argument("--expect-digest")
    parser.add_argument("--artifact-id")
    parser.add_argument("--expect-version")
    outputs = parser.add_mutually_exclusive_group(required=True)
    outputs.add_argument("--output", type=Path)
    outputs.add_argument("--verify", type=Path)
    args = parser.parse_args()
    if args.archive:
        if not args.expect_digest or not args.artifact_id or args.expect_version or args.verify:
            parser.error("candidate archive requires expected digest, artifact ID and output")
    elif not args.expect_version or args.expect_digest or args.artifact_id:
        parser.error("release tree requires expected version, without candidate artifact identity")
    mode = "candidate_sbom" if args.archive else ("release_sbom_verify" if args.verify else "release_sbom_collection")
    try:
        sums = set(Path("go.sum").read_text().splitlines())
        if args.archive:
            bom, count = collect(args.archive, args.expect_source, args.expect_digest,
                                 args.artifact_id, sums)
        else:
            bom, count = collect_release(args.release_tree, args.expect_source,
                                         args.expect_version, sums)
        data = json.dumps(bom, indent=2, sort_keys=True) + "\n"
        if args.verify:
            if args.verify.is_symlink() or not args.verify.is_file() or args.verify.read_bytes() != data.encode():
                raise ValueError("SBOM does not match installed binary evidence")
        else:
            with args.output.open("x") as out:
                out.write(data)
    except (OSError, ValueError, KeyError, verify.InvalidCandidate, subprocess.SubprocessError) as exc:
        parser.exit(1, f"{mode}=FAIL reason={exc}\n")
    binding = f" archive_sha256={args.expect_digest} artifact_id={args.artifact_id}" if args.archive else ""
    print(f"{mode}=PASS source_sha={args.expect_source}{binding} "
          f"binaries=5 modules={count} scope=linked_go production=false")

if __name__ == "__main__":
    main()
