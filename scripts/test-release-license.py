#!/usr/bin/env python3
"""Release-license collection regressions; no network or actual build required."""
import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("collector", Path(__file__).with_name("collect-release-licenses.py"))
collector = importlib.util.module_from_spec(spec)
spec.loader.exec_module(collector)

class LicenseTest(unittest.TestCase):
    def test_exact_build_dependency_identity(self):
        text = "bin/demo: go1.27.4\n\tpath\tccp/cmd/demo\n\tdep\texample.org/mod\tv1.2.3\th1:abc=\n"
        self.assertEqual(collector.dependencies(text, "go1.27.4"), {("example.org/mod", "v1.2.3"): "h1:abc="})

    def test_replacement_and_missing_checksum_denied(self):
        base = "bin/demo: go1.27.4\n\tdep\texample.org/mod\tv1.2.3\th1:abc=\n"
        for bad in (base + "\t=>\t../mod\t(devel)\n", base.replace("\th1:abc=", ""), base.replace("go1.27.4", "go1.27.3")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                collector.dependencies(bad, "go1.27.4")

    def test_collect_full_text_excludes_source_false_positives(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            (root / "LICENSE").write_bytes(b"copyright fixture\n")
            (root / "NOTICE.txt").write_bytes(b"notice fixture\n")
            (root / "notice_response.go").write_bytes(b"source\n")
            (root / "PATENTS").symlink_to(root / "LICENSE")
            found = collector.documents(root)
            self.assertEqual(found, {"LICENSE": b"copyright fixture\n", "NOTICE.txt": b"notice fixture\n"})

    def test_root_license_required(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            (root / "NOTICE").write_text("not a license")
            with self.assertRaises(ValueError):
                collector.documents(root)

    def test_module_checksum_mismatch_denied(self):
        record = {"Path": "example.org/mod", "Version": "v1.2.3", "Sum": "h1:abc=", "GoModSum": "h1:def=", "Dir": "/fixture"}
        sums = {"example.org/mod v1.2.3 h1:abc=", "example.org/mod v1.2.3/go.mod h1:def="}
        collector.check_module(record, "example.org/mod", "v1.2.3", "h1:abc=", sums)
        with self.assertRaises(ValueError):
            collector.check_module(record, "example.org/mod", "v1.2.3", "h1:wrong=", sums)
        with self.assertRaises(ValueError):
            collector.check_module(record, "example.org/mod", "v1.2.3", "h1:abc=", set())

if __name__ == "__main__":
    unittest.main()
