#!/usr/bin/env python3
"""Offline installer regressions; no executable from a candidate is run."""
import hashlib
import importlib.util
import io
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("verify_candidate", Path(__file__).with_name("verify-candidate.py"))
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)
REVISION = "a" * 40
ROOT = f"ccp-candidate-{REVISION}-linux-amd64"
MIGRATION = "migrations/0001_core.sql"


class CandidateTest(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.addCleanup(self.work.cleanup)
        self.parent = Path(self.work.name)
        self.archive = self.parent / (ROOT + ".tar.gz")
        self.out = self.parent / "out"
        self.out.mkdir()

    def build_info(self, **overrides):
        info = {
            "source_sha": REVISION, "version": "candidate-" + REVISION,
            "build_date": "2026-12-02T00:00:00Z", "os": "linux", "arch": "amd64",
            "go_version": "go1.27.4", "cgo_enabled": "0",
            "numbered_migrations": "1", "production": "false",
        }
        return "".join(f"{k}={v}\n" for k, v in (info | overrides).items()).encode()

    def files(self, **info):
        files = {name: b"fixture, never executed\n" for name in verify.REQUIRED - verify.METADATA}
        files[MIGRATION] = b"SELECT 1;\n"
        files["BUILD-INFO.txt"] = self.build_info(**info)
        files["SHA256SUMS"] = "".join(
            f"{hashlib.sha256(data).hexdigest()}  ./{name}\n" for name, data in sorted(files.items())
        ).encode()
        return files

    def add(self, tar, name, data, kind=tarfile.REGTYPE, link=""):
        member = tarfile.TarInfo(name)
        member.type = kind
        member.linkname = link
        member.size = len(data)
        member.mode = 0o7777  # Extractor must not preserve unsafe mode bits.
        tar.addfile(member, io.BytesIO(data) if data else None)

    def prepare(self, files=None, extra=()):
        with tarfile.open(self.archive, "w:gz") as tar:
            self.add(tar, ROOT, b"", tarfile.DIRTYPE)
            for name, data in (files if files is not None else self.files()).items():
                self.add(tar, ROOT + "/" + name, data)
            for name, data, kind, link in extra:
                self.add(tar, name, data, kind, link)
        self.sidecar()

    def sidecar(self):
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.archive.with_name(self.archive.name + ".sha256").write_text(f"{digest}  {self.archive.name}\n")

    def denied(self, reason=None, extract=True, source=REVISION):
        with self.assertRaises((verify.InvalidCandidate, OSError)) as failure:
            verify.verify_candidate(self.archive, source, self.out if extract else None)
        if reason:
            self.assertEqual(str(failure.exception), reason)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_verify_only_and_private_extract(self):
        self.prepare()
        self.assertEqual(verify.verify_candidate(self.archive, REVISION), (REVISION, "amd64", 1))
        self.assertEqual(list(self.out.iterdir()), [])
        self.assertEqual(verify.verify_candidate(self.archive, REVISION, self.out), (REVISION, "amd64", 1))
        dest = self.out / ROOT
        self.assertEqual(dest.stat().st_mode & 0o7777, 0o700)
        self.assertEqual((dest / "bin/ccp-demo").stat().st_mode & 0o7777, 0o755)
        self.assertEqual((dest / MIGRATION).stat().st_mode & 0o7777, 0o644)
        self.assertEqual((dest / MIGRATION).read_bytes(), b"SELECT 1;\n")
        snapshot = (dest / MIGRATION).read_bytes()
        with self.assertRaises(FileExistsError):
            verify.verify_candidate(self.archive, REVISION, self.out)
        self.assertEqual((dest / MIGRATION).read_bytes(), snapshot)

    def test_wrong_revision(self):
        self.prepare()
        self.denied("archive_source_mismatch", source="b" * 40)

    def test_invalid_outer_checksum(self):
        self.prepare()
        with self.archive.open("ab") as f:
            f.write(b"tamper")
        self.denied("archive_checksum_mismatch")

    def test_manifest_mismatch_with_matching_outer_checksum(self):
        files = self.files()
        files[MIGRATION] = b"tampered\n"
        self.prepare(files)
        self.denied("manifest_mismatch")

    def test_manifest_missing_entry(self):
        files = self.files()
        files["SHA256SUMS"] = b"\n".join(files["SHA256SUMS"].splitlines()[1:]) + b"\n"
        self.prepare(files)
        self.denied("manifest_mismatch")

    def test_duplicate_manifest_entry(self):
        files = self.files()
        files["SHA256SUMS"] += files["SHA256SUMS"].splitlines()[0] + b"\n"
        self.prepare(files)
        self.denied("invalid_manifest")

    def test_wrong_build_identity_with_matching_checksums(self):
        for info in ({"source_sha": "b" * 40}, {"arch": "arm64"},
                     {"production": "true"}, {"numbered_migrations": "2"}):
            with self.subTest(info=info):
                self.prepare(self.files(**info))
                self.denied("build_identity_mismatch")

    def test_duplicate_build_info_even_with_consistent_checksums(self):
        files = self.files()
        files["BUILD-INFO.txt"] += f"source_sha={REVISION}\n".encode()
        files["SHA256SUMS"] = "".join(
            f"{hashlib.sha256(data).hexdigest()}  ./{name}\n"
            for name, data in sorted(files.items()) if name != "SHA256SUMS"
        ).encode()
        self.prepare(files)
        self.denied("invalid_build_info")

    def test_missing_required_binary(self):
        files = self.files()
        del files["bin/ccp-console"]
        self.prepare(files)
        self.denied("missing_required_files")

    def test_missing_chart_file_even_with_consistent_checksums(self):
        for name in sorted(verify.CHART_FILES):
            with self.subTest(name=name):
                files = self.files()
                del files[name]
                files["SHA256SUMS"] = "".join(
                    f"{hashlib.sha256(data).hexdigest()}  ./{path}\n"
                    for path, data in sorted(files.items()) if path != "SHA256SUMS"
                ).encode()
                self.prepare(files)
                self.denied("missing_required_files")

    def test_unexpected_chart_secret_rejected(self):
        self.prepare(extra=[(ROOT + "/charts/ccp-console-reader/templates/secret.yaml",
                             b"fixture, not a secret\n", tarfile.REGTYPE, "")])
        self.denied("unexpected_file")

    def test_independent_archive_digest_must_match_before_extraction(self):
        self.prepare()
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        with self.assertRaisesRegex(verify.InvalidCandidate, "archive_trusted_digest_mismatch"):
            verify.verify_candidate(self.archive, REVISION, self.out, expected_archive_sha256="0" * 64)
        self.assertEqual(list(self.out.iterdir()), [])
        self.assertEqual(verify.verify_candidate(self.archive, REVISION,
                         expected_archive_sha256=digest), (REVISION, "amd64", 1))

    def test_cli_pins_trusted_archive_bytes(self):
        self.prepare()
        trusted_digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        def command(digest):
            return [sys.executable, verify.__file__, "--expect-source", REVISION,
                    "--expect-digest", digest, "--extract-to", str(self.out), str(self.archive)]
        # Replace both archive and sidecar with a different, internally valid
        # archive for the same source SHA. The independent CI digest must win.
        self.prepare(self.files(build_date="2026-12-03T00:00:00Z"))
        denied = subprocess.run(command(trusted_digest), capture_output=True, text=True)
        self.assertEqual(denied.returncode, 1, denied.stderr)
        self.assertIn("archive_trusted_digest_mismatch", denied.stderr)
        self.assertEqual(list(self.out.iterdir()), [])
        self.prepare()
        # gzip headers may change: pin the exact new archive for this success.
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        accepted = subprocess.run(command(digest), capture_output=True, text=True)
        self.assertEqual(accepted.returncode, 0, accepted.stderr)
        self.assertIn("candidate_verify=PASS", accepted.stdout)
        self.assertTrue((self.out / ROOT / MIGRATION).is_file())

    def test_migration_names_and_versions_must_match_installer(self):
        cases = [
            (["migrations/0000_core.sql"], "invalid_migration_sequence"),
            (["migrations/0002_core.sql"], "invalid_migration_sequence"),
            ([MIGRATION, "migrations/0001_other.sql"], "invalid_migration_sequence"),
            ([MIGRATION, "migrations/0003_next.sql"], "invalid_migration_sequence"),
            (["migrations/0001_Core.sql"], "unexpected_file"),
            (["migrations/0001_core-test.sql"], "unexpected_file"),
        ]
        for migrations, reason in cases:
            with self.subTest(migrations=migrations):
                files = self.files(numbered_migrations=str(len(migrations)))
                del files[MIGRATION]
                files.update({name: b"SELECT 1;\n" for name in migrations})
                files["SHA256SUMS"] = "".join(
                    f"{hashlib.sha256(data).hexdigest()}  ./{name}\n"
                    for name, data in sorted(files.items()) if name != "SHA256SUMS"
                ).encode()
                self.prepare(files)
                self.denied(reason, extract=False)

    def test_contiguous_migrations_in_any_archive_order(self):
        files = self.files(numbered_migrations="2")
        first = files.pop(MIGRATION)
        files["migrations/0002_next.sql"] = b"SELECT 2;\n"
        files[MIGRATION] = first
        files["SHA256SUMS"] = "".join(
            f"{hashlib.sha256(data).hexdigest()}  ./{name}\n"
            for name, data in sorted(files.items()) if name != "SHA256SUMS"
        ).encode()
        self.prepare(files)
        self.assertEqual(verify.verify_candidate(self.archive, REVISION, self.out),
                         (REVISION, "amd64", 2))
        self.assertEqual((self.out / ROOT / "migrations/0002_next.sql").read_bytes(), b"SELECT 2;\n")

    def test_failed_copy_does_not_publish_partial_payload(self):
        self.prepare()
        with mock.patch.object(verify.shutil, "copytree", side_effect=OSError("fixture copy failure")):
            with self.assertRaisesRegex(OSError, "fixture copy failure"):
                verify.verify_candidate(self.archive, REVISION, self.out)
        self.assertEqual(list(self.out.iterdir()), [])
        self.assertEqual(verify.verify_candidate(self.archive, REVISION, self.out),
                         (REVISION, "amd64", 1))

    def test_extra_payload(self):
        self.prepare(extra=[(ROOT + "/secret.txt", b"fake", tarfile.REGTYPE, "")])
        self.denied("unexpected_file")

    def test_path_traversal(self):
        for name, reason in (("../escape", "unexpected_archive_root"),
                             ("/tmp/escape", "unexpected_archive_root"),
                             (ROOT + "/../escape", "unexpected_file")):
            with self.subTest(name=name):
                self.prepare(extra=[(name, b"fake", tarfile.REGTYPE, "")])
                self.denied(reason)
                self.assertFalse((self.parent / "escape").exists())

    def test_symlink_hardlink_and_fifo(self):
        for kind in (tarfile.SYMTYPE, tarfile.LNKTYPE, tarfile.FIFOTYPE):
            with self.subTest(kind=kind):
                self.prepare(extra=[(ROOT + "/migrations/0002_link.sql", b"", kind, "/tmp")])
                self.denied("non_regular_member")

    def test_duplicate_member(self):
        self.prepare(extra=[(ROOT + "/README.md", b"duplicate", tarfile.REGTYPE, "")])
        self.denied("duplicate_or_too_many_members")

    def test_decompression_limit(self):
        self.prepare()
        with mock.patch.object(verify, "MAX_TAR", 128):
            self.denied("size_limit")

    def test_wrong_sidecar_filename(self):
        self.prepare()
        sidecar = self.archive.with_name(self.archive.name + ".sha256")
        sidecar.write_text(sidecar.read_text().replace(self.archive.name, "other.tar.gz"))
        self.denied("invalid_sidecar")

    def test_symlink_input_and_sidecar(self):
        self.prepare()
        sidecar = self.archive.with_name(self.archive.name + ".sha256")
        old = self.parent / "other"
        sidecar.rename(old)
        sidecar.symlink_to(old)
        self.denied()
        sidecar.unlink()
        old.rename(sidecar)
        self.archive.rename(old)
        self.archive.symlink_to(old)
        self.denied()

    def test_symlink_extraction_parent(self):
        self.prepare()
        link = self.parent / "link"
        link.symlink_to(self.out, target_is_directory=True)
        with self.assertRaisesRegex(verify.InvalidCandidate, "extraction_parent_not_directory"):
            verify.verify_candidate(self.archive, REVISION, link)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_concurrent_extraction_only_one_can_publish(self):
        self.prepare()

        def attempt():
            try:
                verify.verify_candidate(self.archive, REVISION, self.out)
                return True
            except FileExistsError:
                return False

        with ThreadPoolExecutor(max_workers=2) as pool:
            self.assertEqual(sorted(pool.map(lambda _: attempt(), range(2))), [False, True])
        self.assertEqual((self.out / ROOT / MIGRATION).read_bytes(), b"SELECT 1;\n")

    def test_invalid_gzip_with_matching_outer_checksum(self):
        self.archive.write_bytes(b"not gzip")
        self.sidecar()
        self.denied()


if __name__ == "__main__":
    unittest.main()
