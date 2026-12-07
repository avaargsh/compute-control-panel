#!/usr/bin/env python3
"""Verify a trusted CCP candidate archive before optionally extracting it."""
import argparse
from contextlib import contextmanager
import datetime
import gzip
import hashlib
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zlib

MIB = 1024 * 1024
MAX_ARCHIVE = 256 * MIB
MAX_TAR = 512 * MIB
MAX_MEMBERS = 512
MAX_METADATA = 64 * 1024
ARCHIVE = re.compile(r"ccp-candidate-([0-9a-f]{40})-linux-([a-z0-9]+)\.tar\.gz")
SEMVER = r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
RELEASE_ARCHIVE = re.compile(r"ccp-release-(" + SEMVER + r")-([0-9a-f]{40})-linux-([a-z0-9]+)\.tar\.gz")
MIGRATION = re.compile(r"migrations/([0-9]{4})_[a-z0-9_]+\.sql")
BINARIES = {
    "bin/ccp-demo", "bin/ccp-console", "bin/compute-control-panel",
    "bin/migrate", "bin/kueue-observe",
}
EXECUTABLES = BINARIES | {"scripts/save-gpu-observation.sh"}
CHART_FILES = {
    "charts/ccp-console-reader/Chart.yaml",
    "charts/ccp-console-reader/values.yaml",
    "charts/ccp-console-reader/README.md",
    "charts/ccp-console-reader/templates/reader.yaml",
}
REQUIRED = EXECUTABLES | CHART_FILES | {
    "README.md", "BUILD-INFO.txt", "SHA256SUMS",
    "docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md",
    "docs/product/DEMO-CONSOLE-QUICKSTART.md",
    "docs/security/CONSOLE-SESSION-V0.md",
    "native/nvml_probe/main.c", "native/nvml_probe/README.md",
}
DIRECTORIES = {"", "migrations"} | {
    str(parent) for file in REQUIRED for parent in Path(file).parents
    if str(parent) != "."
}
METADATA = {"BUILD-INFO.txt", "SHA256SUMS", "SBOM.cdx.json"}


class InvalidCandidate(Exception):
    pass


def reject(reason):
    raise InvalidCandidate(reason)


def regular_input(path, limit):
    """Never follow a symlink or block opening a FIFO."""
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= limit:
            reject("input_not_bounded_regular_file")
        return os.fdopen(fd, "rb")
    except BaseException:
        os.close(fd)
        raise


def copy_bounded(source, destination, limit):
    digest = hashlib.sha256()
    size = 0
    while chunk := source.read(MIB):
        size += len(chunk)
        if size > limit:
            reject("size_limit")
        digest.update(chunk)
        destination.write(chunk)
    return size, digest.hexdigest()


def read_metadata(path):
    with regular_input(path, MAX_METADATA) as stream:
        data = stream.read(MAX_METADATA + 1)
    if len(data) > MAX_METADATA:
        reject("metadata_size_limit")
    return data.decode("ascii")


def verify_manifest(staged, hashes):
    manifest = {}
    for line in read_metadata(staged / "SHA256SUMS").splitlines():
        match = re.fullmatch(r"([0-9a-f]{64})  \./(.+)", line)
        if not match or match[2] in manifest:
            reject("invalid_manifest")
        manifest[match[2]] = match[1]
    if manifest != {name: digest for name, digest in hashes.items() if name != "SHA256SUMS"}:
        reject("manifest_mismatch")


def read_build_info(path):
    info = {}
    for line in read_metadata(path).splitlines():
        key, sep, value = line.partition("=")
        if not key or not sep or key in info:
            reject("invalid_build_info")
        info[key] = value
    return info


def verify_metadata(staged, hashes, revision, arch, version):
    verify_manifest(staged, hashes)
    info = read_build_info(staged / "BUILD-INFO.txt")
    # Match internal/migrate.Load: valid filenames and a contiguous sequence
    # starting at 0001. A checksummed but un-installable bundle is not valid.
    versions = sorted(int(match[1]) for name in hashes if (match := MIGRATION.fullmatch(name)))
    if versions != list(range(1, len(versions) + 1)):
        reject("invalid_migration_sequence")
    expected = {
        "source_sha": revision, "version": version,
        "os": "linux", "arch": arch, "cgo_enabled": "0", "production": "false",
        "numbered_migrations": str(len(versions)),
    }
    if set(info) != set(expected) | {"build_date", "go_version"} or any(
        info.get(key) != value for key, value in expected.items()
    ):
        reject("build_identity_mismatch")
    if not re.fullmatch(r"go[0-9]+\.[0-9]+(?:\.[0-9]+)?", info["go_version"]):
        reject("invalid_go_version")
    try:
        datetime.datetime.strptime(info["build_date"], "%Y-%m-%dT%H:%M:%SZ")
    except ValueError:
        reject("invalid_build_date")
    return int(expected["numbered_migrations"])


def inspect_tar(raw, staged, root, required=REQUIRED, *, directories=DIRECTORIES,
                executables=EXECUTABLES, allow_migrations=True):
    hashes, seen = {}, set()
    with tarfile.open(fileobj=raw, mode="r:") as archive:
        for member in archive:
            name = member.name
            if name in seen or len(seen) >= MAX_MEMBERS:
                reject("duplicate_or_too_many_members")
            seen.add(name)
            if name == root:
                relative = ""
            elif name.startswith(root + "/"):
                relative = name[len(root) + 1:]
            else:
                reject("unexpected_archive_root")
            if member.isdir():
                if relative not in directories or member.size != 0:
                    reject("unexpected_directory")
                continue
            if (member.type not in (tarfile.REGTYPE, tarfile.AREGTYPE)
                    or getattr(member, "sparse", None) is not None):
                reject("non_regular_member")
            if relative not in required and not (allow_migrations and MIGRATION.fullmatch(relative)):
                reject("unexpected_file")
            if not 0 < member.size <= (MAX_METADATA if relative in METADATA else MAX_TAR):
                reject("member_size_limit")
            # Only exact allowlisted relative paths reach the filesystem.
            target = staged / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.extractfile(member) as source, target.open("xb") as output:
                size, digest = copy_bounded(source, output, member.size)
            if size != member.size:
                reject("truncated_member")
            target.chmod(0o755 if relative in executables else 0o644)
            hashes[relative] = digest
    if not required <= hashes.keys() or (allow_migrations and not any(MIGRATION.fullmatch(name) for name in hashes)):
        reject("missing_required_files")
    return hashes


@contextmanager
def staged_archive(archive, root, digest, required=REQUIRED, *, directories=DIRECTORIES,
                   executables=EXECUTABLES, allow_migrations=True):
    """Yield a private payload only after checking the exact compressed bytes."""
    with tempfile.TemporaryDirectory(prefix="ccp-verify-") as work:
        staged = Path(work) / "payload"
        staged.mkdir(mode=0o700)
        # Pin the private bytes that will be parsed; never re-open the archive
        # after hashing it, even if the original input path changes.
        with tempfile.TemporaryFile() as compressed, regular_input(archive, MAX_ARCHIVE) as source:
            _, actual = copy_bounded(source, compressed, MAX_ARCHIVE)
            if actual != digest:
                reject("archive_checksum_mismatch")
            compressed.seek(0)
            with gzip.GzipFile(fileobj=compressed) as zipped, tempfile.TemporaryFile() as raw:
                copy_bounded(zipped, raw, MAX_TAR)
                raw.seek(0)
                hashes = inspect_tar(raw, staged, root, required, directories=directories,
                                     executables=executables, allow_migrations=allow_migrations)
        yield staged, hashes


def publish_payload(staged, parent, root):
    parent = Path(parent)
    if parent.is_symlink() or not parent.is_dir():
        reject("extraction_parent_not_directory")
    destination = parent / root
    # Exclusive mkdir, not overwrite-capable rename. The parent must be
    # trusted; never extract into a shared writable directory.
    destination.mkdir(mode=0o700)
    try:
        shutil.copytree(staged, destination, dirs_exist_ok=True)
        destination.chmod(0o700)
    except BaseException:
        shutil.rmtree(destination)
        raise


def verify_release_signature(sidecar, public_key, signature, fingerprint):
    # The independently trusted fingerprint binds the canonical Ed25519 public
    # key, not a key supplied by the archive distributor without verification.
    if not re.fullmatch(r"[0-9a-f]{64}", fingerprint):
        reject("invalid_release_key_fingerprint")
    with regular_input(public_key, MAX_METADATA) as stream:
        key = stream.read(MAX_METADATA + 1)
    with regular_input(signature, 64) as stream:
        sig = stream.read(65)
    if len(key) > MAX_METADATA or len(sig) != 64:
        reject("invalid_release_signature_input")
    try:
        with tempfile.TemporaryDirectory(prefix="ccp-signature-") as work:
            directory = Path(work)
            pem, der = directory / "key.pem", directory / "key.der"
            message, signed = directory / "message", directory / "signature"
            pem.write_bytes(key)
            message.write_bytes(sidecar.encode("ascii"))
            signed.write_bytes(sig)
            canonical = subprocess.run(
                ["openssl", "pkey", "-pubin", "-in", str(pem), "-outform", "DER"],
                capture_output=True, timeout=10, check=False,
            )
            public = canonical.stdout
            # RFC 8410 Ed25519 SubjectPublicKeyInfo: OID 1.3.101.112,
            # absent parameters, and a 32-byte public key.
            if (canonical.returncode != 0 or len(public) != 44
                    or not public.startswith(bytes.fromhex("302a300506032b6570032100"))):
                reject("invalid_release_public_key")
            if hashlib.sha256(public).hexdigest() != fingerprint:
                reject("release_key_fingerprint_mismatch")
            der.write_bytes(public)
            result = subprocess.run(
                ["openssl", "pkeyutl", "-verify", "-pubin", "-keyform", "DER",
                 "-inkey", str(der), "-rawin", "-in", str(message), "-sigfile", str(signed)],
                capture_output=True, timeout=10, check=False,
            )
            if result.returncode != 0:
                reject("release_signature_invalid")
    except (OSError, subprocess.TimeoutExpired):
        reject("release_signature_verifier_unavailable")


def verify_candidate(archive, expected_source, extract_to=None, *, expected_version=None,
                     public_key=None, signature=None, key_fingerprint=None,
                     expected_archive_sha256=None):
    signed = (public_key, signature, key_fingerprint)
    if any(value is not None for value in signed):
        if expected_version is None or any(value is None for value in signed):
            reject("release_signature_requires_version_key_signature_fingerprint")
    archive = Path(archive)
    required = REQUIRED
    if expected_version is None:
        match = ARCHIVE.fullmatch(archive.name)
        if not match or match[1] != expected_source:
            reject("archive_source_mismatch")
        revision, arch = match.groups()
        version = "candidate-" + revision
    else:
        match = RELEASE_ARCHIVE.fullmatch(archive.name)
        if not match or match[1] != expected_version or match[2] != expected_source:
            reject("release_identity_mismatch")
        version, revision, arch = match.groups()
        required = REQUIRED | {"LICENSE", "NOTICE", "THIRD-PARTY-LICENSES.txt", "SBOM.cdx.json"}
    root = archive.name.removesuffix(".tar.gz")
    sidecar = read_metadata(archive.with_name(archive.name + ".sha256"))
    expected = re.fullmatch(r"([0-9a-f]{64})  " + re.escape(archive.name) + r"\n", sidecar)
    if not expected:
        reject("invalid_sidecar")
    if expected_archive_sha256 is not None and (not re.fullmatch(r"[0-9a-f]{64}", expected_archive_sha256)
            or expected[1] != expected_archive_sha256):
        reject("archive_trusted_digest_mismatch")
    if public_key is not None:
        verify_release_signature(sidecar, public_key, signature, key_fingerprint)
    with staged_archive(archive, root, expected[1], required) as (staged, hashes):
        migrations = verify_metadata(staged, hashes, revision, arch, version)
        if extract_to is not None:
            publish_payload(staged, extract_to, root)
    return revision, arch, migrations


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path, help="candidate .tar.gz with adjacent .sha256")
    parser.add_argument("--expect-source", required=True, help="40-character SHA from the trusted CI run")
    parser.add_argument("--expect-digest", help="independently trusted lowercase SHA-256 of the inner archive")
    parser.add_argument("--extract-to", type=Path, help="existing trusted directory; creates a new candidate subdirectory")
    parser.add_argument("--expect-version", help="explicit trusted stable release version; default verifies candidates only")
    parser.add_argument("--release-public-key", type=Path, help="independently trusted Ed25519 public key PEM")
    parser.add_argument("--release-signature", type=Path, help="raw detached signature of the exact .sha256 sidecar")
    parser.add_argument("--release-key-fingerprint", help="independently trusted lowercase SHA256 of DER public key")
    args = parser.parse_args()
    marker = "release_verify" if args.expect_version is not None else "candidate_verify"
    try:
        revision, arch, migrations = verify_candidate(args.archive, args.expect_source, args.extract_to,
            expected_version=args.expect_version, public_key=args.release_public_key,
            signature=args.release_signature, key_fingerprint=args.release_key_fingerprint,
            expected_archive_sha256=args.expect_digest)
    except InvalidCandidate as error:
        parser.exit(1, f"{marker}=FAIL reason={error}\n")
    except FileExistsError:
        parser.exit(1, f"{marker}=FAIL reason=destination_exists\n")
    except (OSError, UnicodeError, ValueError, tarfile.TarError, EOFError, zlib.error):
        parser.exit(1, f"{marker}=FAIL reason=unreadable_or_invalid_input\n")
    extracted = "yes" if args.extract_to is not None else "no"
    version_field = f" version={args.expect_version}" if args.expect_version is not None else ""
    signature_verified = str(args.release_public_key is not None).lower()
    print(f"{marker}=PASS{version_field} source_sha={revision} os=linux arch={arch} "
          f"binaries=5 numbered_migrations={migrations} extracted={extracted} "
          f"executed=false signature_verified={signature_verified} production=false")


if __name__ == "__main__":
    main()
