#!/usr/bin/env python3
"""Bind the tested cleanup image archive and Helm package to a downloadable candidate.

No registry digest/signature or whole-image OS SBOM is claimed. Verification
does not execute or extract an untrusted archive. An independently obtained
SHA256SUMS digest is mandatory.
"""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
spec = importlib.util.spec_from_file_location("ccp_sbom", HERE / "collect-candidate-sbom.py")
sbom = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sbom)

IMAGE = "cleanup-image.tar"
CHART = "cleanup-chart.tgz"
INVENTORY = "SBOM.cdx.json"
INFO = "BUILD-INFO.json"
SUMS = "SHA256SUMS"
DOCS = {"README.md": "docs/operations/PD-CLEANUP-CANDIDATE.md",
        "PD-CLEANUP-WORKER.md": "docs/operations/PD-CLEANUP-WORKER.md",
        "LICENSE": "LICENSE", "NOTICE": "NOTICE"}
PAYLOAD = {IMAGE, CHART, INVENTORY, INFO, *DOCS}
CHART_FILES = {"ccp-pd-cleanup/Chart.yaml", "ccp-pd-cleanup/values.yaml",
               "ccp-pd-cleanup/README.md", "ccp-pd-cleanup/templates/worker.yaml"}
DIGEST = r"[0-9a-f]{64}"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(path):
    return sbom.sha256(path)


def encoded(document):
    return (json.dumps(document, indent=2, sort_keys=True) + "\n").encode()


def checksum_manifest(checksums):
    return "".join(f"{checksums[name]}  {name}\n" for name in sorted(PAYLOAD)).encode()


def regular(path):
    require(path.is_file() and not path.is_symlink(), "missing regular file: " + path.name)


def tar_json(tar, name):
    members = [member for member in tar.getmembers() if member.name == name]
    require(len(members) == 1 and members[0].isfile() and 0 < members[0].size <= 4 << 20,
            "invalid image metadata entry: " + name)
    with tar.extractfile(members[0]) as stream:
        raw = stream.read()
    return raw, json.loads(raw)


def verify_image(path, revision, image_id, arch):
    """Check the exported Docker config digest, not a registry manifest digest."""
    with tarfile.open(path, "r:") as tar:
        _, manifest = tar_json(tar, "manifest.json")
        require(isinstance(manifest, list) and len(manifest) == 1, "expected one saved image")
        item = manifest[0]
        require(item["RepoTags"] == ["ccp-pd-cleanup:ci-" + revision], "wrong saved image tag")
        config_raw, config = tar_json(tar, item["Config"])
        require("sha256:" + hashlib.sha256(config_raw).hexdigest() == image_id,
                "saved image config digest mismatch")
        runtime = config["config"]
        require(config["os"] == "linux" and config["architecture"] == arch and
                runtime["User"] == "65532:65532" and
                runtime["Entrypoint"] == ["/usr/local/bin/ccp-pd-cleanup"] and
                runtime["Labels"]["org.opencontainers.image.revision"] == revision,
                "saved image platform, source or runtime identity mismatch")


def verify_chart(path):
    with tarfile.open(path, "r:gz") as tar:
        members = tar.getmembers()
        require(len(members) == len(CHART_FILES) and
                {member.name for member in members} == CHART_FILES and
                all(member.isfile() and 0 < member.size < 1 << 20 for member in members),
                "unexpected Helm package contents")


def image_sbom(binary, revision, arch, image_id, image_digest, go_version):
    regular(binary)
    # Reuse strict linked Go inventory logic; this binary was extracted from
    # the image built from git archive, so it deliberately has no VCS fields.
    with tempfile.TemporaryDirectory(prefix="ccp-cleanup-sbom-") as temp:
        tree = Path(temp)
        (tree / "bin").mkdir()
        shutil.copyfile(binary, tree / "bin/ccp-pd-cleanup")
        (tree / "BUILD-INFO.txt").write_text(
            f"source_sha={revision}\nversion={revision}\nos=linux\narch={arch}\n"
            f"go_version={go_version}\ncgo_enabled=0\nproduction=false\n")
        root = {"type": "container", "name": "ccp-pd-cleanup", "version": revision,
                "bom-ref": "image-config:" + image_id,
                "hashes": sbom.digest_field(image_id.removeprefix("sha256:"))}
        document, count = sbom.collect_tree(
            tree, revision, arch, set((ROOT / "go.sum").read_text().splitlines()), root,
            binary_names=("ccp-pd-cleanup",), source_archive=True,
            image_archive_sha256=image_digest, image_config_id=image_id)
        return encoded(document), count, digest(tree / "bin/ccp-pd-cleanup")


def create(output, revision, image_id, arch, image, chart, binary, *,
           expected_image_digest, expected_chart_digest):
    for file in (image, chart, binary):
        regular(file)
    validate_identity(revision, image_id, arch)
    require(re.fullmatch(DIGEST, expected_image_digest) and re.fullmatch(DIGEST, expected_chart_digest),
            "invalid tested artifact digest")
    go_version = subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip()
    require(go_version == "go1.27.4", "unexpected image inspection Go toolchain")
    # The destination parent is trusted. Only this invocation's newly created
    # directory may be cleaned up, never a previous candidate.
    output.mkdir(mode=0o700)
    try:
        shutil.copyfile(image, output / IMAGE)
        shutil.copyfile(chart, output / CHART)
        # Bind the delivered copies, not a prior check of the source paths,
        # to the independently captured pre-test image and chart digests.
        image_digest, chart_digest = digest(output / IMAGE), digest(output / CHART)
        require(image_digest == expected_image_digest, "tested image digest mismatch")
        require(chart_digest == expected_chart_digest, "tested chart digest mismatch")
        verify_image(output / IMAGE, revision, image_id, arch)
        verify_chart(output / CHART)
        document, count, binary_digest = image_sbom(binary, revision, arch, image_id, image_digest, go_version)
        for name, source in DOCS.items():
            shutil.copyfile(ROOT / source, output / name)
        (output / INVENTORY).write_bytes(document)
        metadata = {"format": "ccp-pd-cleanup-candidate/v1", "source_sha": revision,
                    "image_tag": "ccp-pd-cleanup:ci-" + revision,
                    "image_config_id": image_id, "os": "linux", "arch": arch,
                    "go_version": go_version, "binary_sha256": binary_digest,
                    "image_archive_sha256": image_digest, "chart_sha256": chart_digest,
                    "sbom_sha256": digest(output / INVENTORY), "linked_go_modules": count,
                    "sbom_scope": "linked_go_only", "production": False, "signed": False}
        (output / INFO).write_bytes(encoded(metadata))
        checksums = {name: digest(output / name) for name in PAYLOAD - {IMAGE, CHART, INVENTORY}}
        checksums.update({IMAGE: image_digest, CHART: chart_digest, INVENTORY: metadata["sbom_sha256"]})
        # The manifest is the completion marker and is written last.
        (output / SUMS).write_bytes(checksum_manifest(checksums))
    except BaseException:
        shutil.rmtree(output)
        raise
    return metadata


def validate_identity(revision, image_id, arch):
    require(re.fullmatch(r"[0-9a-f]{40}", revision) and
            re.fullmatch("sha256:" + DIGEST, image_id) and arch in {"amd64", "arm64"},
            "invalid source, image config or architecture identity")


def verify(directory, revision, expected_checksums, binary=None):
    require(directory.is_dir() and not directory.is_symlink(), "expected candidate directory")
    require({path.name for path in directory.iterdir()} == PAYLOAD | {SUMS},
            "unexpected candidate file set")
    for name in PAYLOAD | {SUMS}:
        regular(directory / name)
    # Verify and compare the same manifest bytes. Never check one read of
    # the manifest against the trusted digest and then trust another read.
    manifest = sbom.verify.read_metadata(directory / SUMS).encode("ascii")
    require(re.fullmatch(DIGEST, expected_checksums) and
            hashlib.sha256(manifest).hexdigest() == expected_checksums, "trusted checksum manifest digest mismatch")
    checksums = {name: digest(directory / name) for name in PAYLOAD}
    require(manifest == checksum_manifest(checksums), "candidate file digest mismatch")
    info = json.loads((directory / INFO).read_bytes())
    validate_identity(revision, info["image_config_id"], info["arch"])
    require(info["format"] == "ccp-pd-cleanup-candidate/v1" and
            info["source_sha"] == revision and info["image_tag"] == "ccp-pd-cleanup:ci-" + revision and
            info["os"] == "linux" and info["go_version"] == "go1.27.4" and
            info["sbom_scope"] == "linked_go_only" and info["production"] is False and info["signed"] is False and
            info["image_archive_sha256"] == checksums[IMAGE] and
            info["chart_sha256"] == checksums[CHART] and
            info["sbom_sha256"] == checksums[INVENTORY] and
            re.fullmatch(DIGEST, info["binary_sha256"]) and
            type(info["linked_go_modules"]) is int and info["linked_go_modules"] > 0,
            "candidate metadata identity mismatch")
    inventory = json.loads((directory / INVENTORY).read_bytes())
    root = inventory["metadata"]["component"]
    components = inventory["components"]
    binary_components = [item for item in components if item["type"] == "application"]
    require(inventory["bomFormat"] == "CycloneDX" and inventory["specVersion"] == "1.6" and
            root == {"type": "container", "name": "ccp-pd-cleanup", "version": revision,
                     "bom-ref": "image-config:" + info["image_config_id"],
                     "hashes": sbom.digest_field(info["image_config_id"].removeprefix("sha256:"))} and
            len(binary_components) == 1 and binary_components[0]["name"] == "ccp-pd-cleanup" and
            binary_components[0]["hashes"] == sbom.digest_field(info["binary_sha256"]) and
            sum(item["type"] == "library" for item in components) == info["linked_go_modules"],
            "SBOM identity mismatch")
    verify_image(directory / IMAGE, revision, info["image_config_id"], info["arch"])
    verify_chart(directory / CHART)
    if binary is not None:
        document, count, binary_digest = image_sbom(binary, revision, info["arch"], info["image_config_id"],
                                                    info["image_archive_sha256"], info["go_version"])
        require(binary_digest == info["binary_sha256"], "loaded image binary digest mismatch")
        require(document == (directory / INVENTORY).read_bytes() and count == info["linked_go_modules"],
                "SBOM does not match loaded image binary evidence")
    return info


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="mode", required=True)
    pack = sub.add_parser("create")
    pack.add_argument("--source", required=True)
    pack.add_argument("--image-id", required=True)
    pack.add_argument("--arch", required=True)
    pack.add_argument("--expect-image-digest", required=True, help="SHA-256 of the tested Docker archive")
    pack.add_argument("--expect-chart-digest", required=True, help="SHA-256 of the tested Helm package")
    for name in ("image", "chart", "binary", "output"):
        pack.add_argument("--" + name, type=Path, required=True)
    check = sub.add_parser("verify")
    check.add_argument("--source", required=True)
    check.add_argument("--expect-checksums", required=True)
    check.add_argument("--binary", type=Path)
    check.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        if args.mode == "create":
            info = create(args.output, args.source, args.image_id, args.arch, args.image, args.chart, args.binary,
                          expected_image_digest=args.expect_image_digest, expected_chart_digest=args.expect_chart_digest)
            checksums_digest = digest(args.output / SUMS)
        else:
            info = verify(args.directory, args.source, args.expect_checksums, args.binary)
            checksums_digest = args.expect_checksums
    except (OSError, ValueError, KeyError, TypeError, tarfile.TarError, subprocess.SubprocessError,
            sbom.verify.InvalidCandidate) as exc:
        parser.exit(1, f"pd_cleanup_candidate_{args.mode}=FAIL reason={exc}\n")
    print(f"pd_cleanup_candidate_{args.mode}=PASS source_sha={args.source} "
          f"checksums_sha256={checksums_digest} image_config_id={info['image_config_id']} "
          f"image_archive_sha256={info['image_archive_sha256']} chart_sha256={info['chart_sha256']} "
          f"linked_go_modules={info['linked_go_modules']} production=false signed=false")


if __name__ == "__main__":
    main()
