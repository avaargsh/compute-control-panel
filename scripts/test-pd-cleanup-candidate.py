#!/usr/bin/env python3
"""Offline artifact verifier regressions; real image/Helm and SBOM in Kind CI."""
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("candidate", Path(__file__).with_name("pd-cleanup-candidate.py"))
candidate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(candidate)

REV = "a" * 40


def member(tar, name, data):
    info = tarfile.TarInfo(name)
    info.size = len(data)
    tar.addfile(info, io.BytesIO(data))


class Contract(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        config = json.dumps({"os": "linux", "architecture": "amd64",
                             "config": {"User": "65532:65532",
                                        "Entrypoint": ["/usr/local/bin/ccp-pd-cleanup"],
                                        "Labels": {"org.opencontainers.image.revision": REV}}}).encode()
        self.image_id = "sha256:" + hashlib.sha256(config).hexdigest()
        self.image = self.directory / candidate.IMAGE
        self.write_image(config)
        with tarfile.open(self.directory / candidate.CHART, "w:gz") as tar:
            for name in candidate.CHART_FILES:
                member(tar, name, b"test only")
        for name in candidate.DOCS:
            (self.directory / name).write_text("fixture documentation")
        (self.directory / candidate.INVENTORY).write_text(json.dumps({
            "bomFormat": "CycloneDX", "specVersion": "1.6",
            "metadata": {"component": {"type": "container", "name": "ccp-pd-cleanup", "version": REV,
                                        "bom-ref": "image-config:" + self.image_id,
                                        "hashes": candidate.sbom.digest_field(self.image_id.removeprefix("sha256:"))}},
            "components": [{"type": "application", "name": "ccp-pd-cleanup",
                            "hashes": candidate.sbom.digest_field("b" * 64)},
                           {"type": "library"}]}))
        self.info = {"format": "ccp-pd-cleanup-candidate/v1", "source_sha": REV,
                     "image_tag": "ccp-pd-cleanup:ci-" + REV,
                     "image_config_id": self.image_id, "os": "linux", "arch": "amd64",
                     "go_version": "go1.27.5", "binary_sha256": "b" * 64,
                     "image_archive_sha256": candidate.digest(self.image),
                     "chart_sha256": candidate.digest(self.directory / candidate.CHART),
                     "sbom_sha256": candidate.digest(self.directory / candidate.INVENTORY),
                     "linked_go_modules": 1, "sbom_scope": "linked_go_only",
                     "production": False, "signed": False}
        self.rehash()

    def write_image(self, config, tag="ccp-pd-cleanup:ci-" + REV):
        with tarfile.open(self.image, "w:") as tar:
            member(tar, "manifest.json", json.dumps([{"Config": "config.json", "RepoTags": [tag]}]).encode())
            member(tar, "config.json", config)

    def rehash(self):
        (self.directory / candidate.INFO).write_bytes(candidate.encoded(self.info))
        (self.directory / candidate.SUMS).write_bytes(candidate.checksum_manifest(self.directory))
        self.expected = candidate.digest(self.directory / candidate.SUMS)

    def verify(self, revision=REV, expected=None):
        return candidate.verify(self.directory, revision, expected or self.expected)

    def test_integrity_and_identity(self):
        self.assertEqual(self.verify(), self.info)
        with self.assertRaisesRegex(ValueError, "metadata identity"):
            self.verify("f" * 40)
        with self.assertRaisesRegex(ValueError, "manifest digest mismatch"):
            self.verify(expected="c" * 64)

    def test_rejects_old_or_unapproved_toolchain_even_if_rehashed(self):
        for version in ("go1.27.4", "go1.27.6", "devel"):
            with self.subTest(version=version):
                self.info["go_version"] = version
                self.rehash()
                with self.assertRaisesRegex(ValueError, "metadata identity"):
                    self.verify()

    def test_create_requires_exact_patched_inspection_toolchain(self):
        for version in ("go1.27.4", "go1.27.6", "devel"):
            with self.subTest(version=version), \
                 mock.patch.object(candidate.subprocess, "check_output", return_value=version + "\n"), \
                 mock.patch.object(candidate, "image_sbom") as collect:
                with self.assertRaisesRegex(ValueError, "unexpected image inspection Go toolchain"):
                    candidate.create(self.directory / "output", REV, self.image_id, "amd64",
                                     self.image, self.directory / candidate.CHART, self.image)
                collect.assert_not_called()
        with mock.patch.object(candidate.subprocess, "check_output", return_value="go1.27.5\n"), \
             mock.patch.object(candidate, "image_sbom", side_effect=RuntimeError("SBOM stage reached")) as collect:
            with self.assertRaisesRegex(RuntimeError, "SBOM stage reached"):
                candidate.create(self.directory / "output", REV, self.image_id, "amd64",
                                 self.image, self.directory / candidate.CHART, self.image)
            self.assertEqual(collect.call_args.args[-1], "go1.27.5")

    def test_cleanup_delivery_toolchain_matches_build_and_ci(self):
        root = Path(__file__).resolve().parents[1]
        self.assertIn("FROM golang:1.27.5-bookworm@sha256:",
                      (root / "Dockerfile.pd-cleanup").read_text())
        self.assertIn("go-version: '1.27.5'",
                      (root / ".github/workflows/kueue-kind-smoke.yml").read_text())
        self.assertIn('test "$(go env GOVERSION)" = go1.27.5',
                      (root / "scripts/verify-pd-cleanup-candidate-ci.sh").read_text())

    def test_tampered_file_rejected(self):
        (self.directory / candidate.CHART).write_bytes(b"tampered")
        with self.assertRaisesRegex(ValueError, "file digest mismatch"):
            self.verify()

    def test_rehashed_candidate_rejected_by_independent_digest(self):
        original = self.expected
        (self.directory / "README.md").write_text("replaced")
        self.rehash()
        with self.assertRaisesRegex(ValueError, "manifest digest"):
            self.verify(expected=original)

    def test_file_set_and_symlink(self):
        extra = self.directory / "credentials"
        extra.write_text("fixture")
        with self.assertRaisesRegex(ValueError, "file set"):
            self.verify()
        extra.unlink()
        (self.directory / "README.md").unlink()
        (self.directory / "README.md").symlink_to("NOTICE")
        with self.assertRaisesRegex(ValueError, "regular file"):
            self.verify()

    def test_rehashed_wrong_image_identity(self):
        self.info["image_config_id"] = "sha256:" + "d" * 64
        inventory = json.loads((self.directory / candidate.INVENTORY).read_bytes())
        inventory["metadata"]["component"]["bom-ref"] = "image-config:" + self.info["image_config_id"]
        inventory["metadata"]["component"]["hashes"] = candidate.sbom.digest_field("d" * 64)
        (self.directory / candidate.INVENTORY).write_bytes(candidate.encoded(inventory))
        self.info["sbom_sha256"] = candidate.digest(self.directory / candidate.INVENTORY)
        self.rehash()
        with self.assertRaisesRegex(ValueError, "config digest mismatch"):
            self.verify()

    def test_rehashed_wrong_inventory(self):
        self.info["binary_sha256"] = "f" * 64
        self.rehash()
        with self.assertRaisesRegex(ValueError, "SBOM identity mismatch"):
            self.verify()

    def test_rehashed_unexpected_chart_member(self):
        with tarfile.open(self.directory / candidate.CHART, "w:gz") as tar:
            for name in candidate.CHART_FILES | {"ccp-pd-cleanup/secret.yaml"}:
                member(tar, name, b"fixture")
        self.info["chart_sha256"] = candidate.digest(self.directory / candidate.CHART)
        self.rehash()
        with self.assertRaisesRegex(ValueError, "Helm package contents"):
            self.verify()


class Guide(unittest.TestCase):
    def test_worker_and_chart_guides_distinguish_source_and_download_layouts(self):
        root = Path(__file__).resolve().parent.parent
        worker = (root / "docs/operations/PD-CLEANUP-WORKER.md").read_text(encoding="utf-8")
        chart = (root / "charts/ccp-pd-cleanup/README.md").read_text(encoding="utf-8")
        self.assertNotIn("](../../", worker)
        self.assertNotIn("](PD-CLEANUP-CANDIDATE.md)", worker)
        self.assertIn("`docs/operations/PD-CLEANUP-CANDIDATE.md`", worker)
        self.assertIn("`README.md` in the downloaded candidate directory", worker)
        self.assertIn("`ccp-pd-cleanup/README.md`", worker)
        self.assertNotIn("](../../", chart)
        self.assertIn("`docs/operations/PD-CLEANUP-WORKER.md`", chart)
        self.assertIn("`PD-CLEANUP-WORKER.md` in the downloaded candidate directory", chart)
        self.assertIn("`cleanup-chart.tgz`", chart)


if __name__ == "__main__":
    unittest.main()
