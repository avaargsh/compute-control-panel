#!/usr/bin/env python3
"""Verify and optionally extract the unsigned, opt-in React preview without execution."""
import argparse
import datetime
import gzip
import json
from pathlib import Path
import re
import shutil
import tarfile
import tempfile
import zlib
from importlib.util import spec_from_file_location, module_from_spec

spec = spec_from_file_location("ccp_archive", Path(__file__).with_name("verify-candidate.py"))
base = module_from_spec(spec)
spec.loader.exec_module(base)
EXECUTABLES = {"bin/ccp-demo", "bin/ccp-console"}
REQUIRED = EXECUTABLES | {"README.md", "LICENSE", "NOTICE", "BUILD-INFO.txt", "SHA256SUMS",
                         "THIRD-PARTY-GO-LICENSES.txt", "THIRD-PARTY-NPM-LICENSES.txt", "SBOM.cdx.json"}
ARCHIVE = re.compile(r"ccp-react-preview-([0-9a-f]{40})-linux-([a-z0-9]+)\.tar\.gz")

def check_info(staged, hashes, revision, arch):
    base.verify_manifest(staged, hashes)
    info = {}
    for line in base.read_metadata(staged / "BUILD-INFO.txt").splitlines():
        key, sep, value = line.partition("=")
        if not sep or key in info:
            base.reject("invalid_build_info")
        info[key] = value
    version = "react-preview-" + revision
    fixed = {"source_sha": revision, "version": version, "os": "linux", "arch": arch,
             "cgo_enabled": "0", "production": "false", "legal_approval": "false"}
    patterns = {"build_date": r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z",
                "go_version": r"go\d+\.\d+\.\d+", "node_version": r"v\d+\.\d+\.\d+",
                "npm_version": r"\d+\.\d+\.\d+", "npm_lock_sha256": r"[0-9a-f]{64}"}
    if set(info) != set(fixed) | set(patterns) or any(info.get(k) != v for k, v in fixed.items()):
        base.reject("build_identity_mismatch")
    if any(not re.fullmatch(pattern, info[key]) for key, pattern in patterns.items()):
        base.reject("invalid_build_metadata")
    datetime.datetime.strptime(info["build_date"], "%Y-%m-%dT%H:%M:%SZ")
    bom = json.loads(base.read_metadata(staged / "SBOM.cdx.json"))
    root = bom["metadata"]["component"]
    if (bom["bomFormat"], bom["specVersion"], root["bom-ref"], root["version"]) != (
            "CycloneDX", "1.6", "react-preview:" + revision, version):
        base.reject("sbom_identity_mismatch")
    components = {c["bom-ref"]: c for c in bom["components"]}
    if len(components) != len(bom["components"]):
        base.reject("duplicate_sbom_component")
    properties = {p["name"]: p["value"] for p in bom["metadata"]["properties"]}
    if properties.get("ccp:npm_lock_sha256") != info["npm_lock_sha256"]:
        base.reject("sbom_lock_mismatch")
    for path in EXECUTABLES:
        component = components["binary:" + Path(path).name]
        if component["hashes"] != [{"alg": "SHA-256", "content": hashes[path]}]:
            base.reject("sbom_binary_checksum_mismatch")

def verify(archive, expected_source, expected_digest, extract_to=None):
    match = ARCHIVE.fullmatch(archive.name)
    if not match or match[1] != expected_source:
        base.reject("archive_source_mismatch")
    revision, arch = match.groups()
    if not re.fullmatch(r"[0-9a-f]{64}", expected_digest):
        base.reject("invalid_trusted_digest")
    sidecar = base.read_metadata(archive.with_name(archive.name + ".sha256"))
    if sidecar != expected_digest + "  " + archive.name + "\n":
        base.reject("archive_trusted_digest_mismatch")
    root = archive.name.removesuffix(".tar.gz")
    with tempfile.TemporaryDirectory(prefix="ccp-react-verify-") as work:
        staged = Path(work) / "payload"
        staged.mkdir(mode=0o700)
        with tempfile.TemporaryFile() as compressed, base.regular_input(archive, base.MAX_ARCHIVE) as source:
            _, digest = base.copy_bounded(source, compressed, base.MAX_ARCHIVE)
            if digest != expected_digest:
                base.reject("archive_checksum_mismatch")
            compressed.seek(0)
            with gzip.GzipFile(fileobj=compressed) as zipped, tempfile.TemporaryFile() as raw:
                base.copy_bounded(zipped, raw, base.MAX_TAR)
                raw.seek(0)
                hashes = base.inspect_tar(raw, staged, root, REQUIRED,
                    directories={"", "bin"}, executables=EXECUTABLES, allow_migrations=False)
        check_info(staged, hashes, revision, arch)
        if extract_to is not None:
            if extract_to.is_symlink() or not extract_to.is_dir():
                base.reject("extraction_parent_not_directory")
            target = extract_to / root
            target.mkdir(mode=0o700)
            try:
                shutil.copytree(staged, target, dirs_exist_ok=True)
                target.chmod(0o700)
            except BaseException:
                shutil.rmtree(target)
                raise
    return revision, arch

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    parser.add_argument("--expect-source", required=True)
    parser.add_argument("--expect-digest", required=True, help="independently trusted archive SHA-256 from CI")
    parser.add_argument("--extract-to", type=Path)
    args = parser.parse_args()
    try:
        revision, arch = verify(args.archive, args.expect_source, args.expect_digest, args.extract_to)
    except base.InvalidCandidate as error:
        parser.exit(1, f"react_preview_verify=FAIL reason={error}\n")
    except (OSError, UnicodeError, ValueError, KeyError, TypeError, tarfile.TarError, EOFError, zlib.error):
        parser.exit(1, "react_preview_verify=FAIL reason=unreadable_or_invalid_input\n")
    print(f"react_preview_verify=PASS source_sha={revision} os=linux arch={arch} binaries=2 "
          f"extracted={'yes' if args.extract_to else 'no'} executed=false signature_verified=false production=false")
