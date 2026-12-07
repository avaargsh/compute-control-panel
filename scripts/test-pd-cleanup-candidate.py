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
                     "go_version": "go1.27.4", "binary_sha256": "b" * 64,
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
        (self.directory / candidate.SUMS).write_bytes(candidate.checksum_manifest(
            {name: candidate.digest(self.directory / name) for name in candidate.PAYLOAD}))
        self.expected = candidate.digest(self.directory / candidate.SUMS)

    def verify(self, revision=REV, expected=None):
        return candidate.verify(self.directory, revision, expected or self.expected)

    def create(self, output):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        binary = Path(tmp.name) / "binary"
        binary.write_bytes(b"fixture binary")
        document = (self.directory / candidate.INVENTORY).read_bytes()
        with mock.patch.object(candidate.subprocess, "check_output", return_value="go1.27.4"), \
                mock.patch.object(candidate, "image_sbom", return_value=(document, 1, "b" * 64)):
            return candidate.create(output, REV, self.image_id, "amd64", self.image,
                                    self.directory / candidate.CHART, binary,
                                    expected_image_digest=self.info["image_archive_sha256"],
                                    expected_chart_digest=self.info["chart_sha256"])

    def test_create_delivers_tested_bytes_and_preserves_existing_output(self):
        output = self.directory / "output"
        metadata = self.create(output)
        self.assertEqual(metadata["image_archive_sha256"], self.info["image_archive_sha256"])
        self.assertEqual(metadata["chart_sha256"], self.info["chart_sha256"])
        self.assertEqual((output / candidate.IMAGE).read_bytes(), self.image.read_bytes())
        self.assertEqual((output / candidate.CHART).read_bytes(), (self.directory / candidate.CHART).read_bytes())
        expected = candidate.digest(output / candidate.SUMS)
        self.assertEqual(candidate.verify(output, REV, expected), metadata)
        with self.assertRaises(FileExistsError):
            self.create(output)
        self.assertEqual(candidate.verify(output, REV, expected), metadata)

    def test_create_copy_failure_leaves_no_partial_directory(self):
        output = self.directory / "output"
        original = candidate.shutil.copyfile

        def fail_chart(source, target, *args, **kwargs):
            if Path(target) == output / candidate.CHART:
                raise OSError("fixture chart copy failed")
            return original(source, target, *args, **kwargs)

        with mock.patch.object(candidate.shutil, "copyfile", side_effect=fail_chart):
            with self.assertRaisesRegex(OSError, "fixture chart copy failed"):
                self.create(output)
        self.assertFalse(output.exists())

    def test_create_rejects_changed_copies_of_tested_artifacts(self):
        output = self.directory / "output"
        original = candidate.shutil.copyfile

        for artifact, reason in ((candidate.IMAGE, "tested image digest mismatch"),
                                 (candidate.CHART, "tested chart digest mismatch")):
            def replace_copy(source, target, *args, **kwargs):
                result = original(source, target, *args, **kwargs)
                if Path(target) == output / artifact:
                    # A structurally valid archive can have different bytes.
                    with Path(target).open("ab") as stream:
                        stream.write(b"changed after acceptance")
                return result

            with self.subTest(artifact=artifact), mock.patch.object(candidate.shutil, "copyfile", side_effect=replace_copy):
                with self.assertRaisesRegex(ValueError, reason):
                    self.create(output)
                self.assertFalse(output.exists())

    def test_image_sbom_digest_uses_the_same_staged_binary(self):
        binary = self.directory / "binary"
        original = b"original binary fixture"
        binary.write_bytes(original)

        def collect(tree, *args, **kwargs):
            self.assertEqual((tree / "bin/ccp-pd-cleanup").read_bytes(), original)
            binary.write_bytes(b"changed source")
            return {"fixture": True}, 1

        with mock.patch.object(candidate.sbom, "collect_tree", side_effect=collect):
            document, count, digest = candidate.image_sbom(
                binary, REV, "amd64", self.image_id, self.info["image_archive_sha256"], "go1.27.4")
        self.assertEqual(json.loads(document), {"fixture": True})
        self.assertEqual(count, 1)
        self.assertEqual(digest, hashlib.sha256(original).hexdigest())
        self.assertNotEqual(digest, candidate.digest(binary))

    def test_integrity_and_identity(self):
        self.assertEqual(self.verify(), self.info)
        with self.assertRaisesRegex(ValueError, "metadata identity"):
            self.verify("f" * 40)
        with self.assertRaisesRegex(ValueError, "manifest digest mismatch"):
            self.verify(expected="c" * 64)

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


if __name__ == "__main__":
    unittest.main()
