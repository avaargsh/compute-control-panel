#!/usr/bin/env python3
"""Offline linked-binary metadata contract regressions."""
import importlib.util
from pathlib import Path
import unittest
import tempfile
from unittest import mock

spec = importlib.util.spec_from_file_location("sbom", Path(__file__).with_name("collect-candidate-sbom.py"))
sbom = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sbom)
REVISION = "a" * 40
MODULE = "example.com/dep"
CHECKSUM = "h1:fixture"
SUMS = {f"{MODULE} v1.0.0 {CHECKSUM}"}

def info():
    return "\n".join(["bin/ccp-console: go1.27.4",
        "\tpath\tgithub.com/avaargsh/compute-control-panel/cmd/ccp-console",
        f"\tdep\t{MODULE}\tv1.0.0\t{CHECKSUM}",
        "\tbuild\tGOOS=linux", "\tbuild\tGOARCH=amd64",
        "\tbuild\tCGO_ENABLED=0", f"\tbuild\tvcs.revision={REVISION}",
        "\tbuild\tvcs.modified=false"])

class Contract(unittest.TestCase):
    def parse(self, text=None, sums=SUMS):
        return sbom.linked_binary(info() if text is None else text, "ccp-console",
                                  REVISION, "amd64", "go1.27.4", sums)

    def test_linked_module(self):
        self.assertEqual(self.parse(), {(MODULE, "v1.0.0"): CHECKSUM})

    def test_wrong_binary_or_build_identity(self):
        for old, new in (("cmd/ccp-console", "cmd/ccp-demo"), ("GOOS=linux", "GOOS=darwin"),
                         ("GOARCH=amd64", "GOARCH=arm64"), ("CGO_ENABLED=0", "CGO_ENABLED=1"),
                         ("vcs.modified=false", "vcs.modified=true"),
                         (REVISION, "b" * 40), ("go1.27.4", "go1.26.0")):
            with self.subTest(old=old), self.assertRaises(ValueError):
                self.parse(info().replace(old, new))

    def test_missing_checksum_and_replaced_module(self):
        with self.assertRaisesRegex(ValueError, "go.sum"):
            self.parse(sums=set())
        with self.assertRaises(ValueError):
            self.parse(info() + "\n\t=>\t./replacement\t(devel)")

    def test_source_archive_mode_keeps_native_vcs_gate(self):
        no_vcs = "\n".join(line for line in info().splitlines() if "vcs." not in line)
        with self.assertRaisesRegex(ValueError, "identity"):
            self.parse(no_vcs)
        self.assertEqual(sbom.linked_binary(no_vcs, "ccp-console", REVISION,
                                           "amd64", "go1.27.4", SUMS, source_archive=True),
                         {(MODULE, "v1.0.0"): CHECKSUM})
        with self.assertRaisesRegex(ValueError, "VCS metadata"):
            sbom.linked_binary(info(), "ccp-console", REVISION, "amd64",
                               "go1.27.4", SUMS, source_archive=True)

    def test_ambiguous_build_info_rejected_before_inspection(self):
        with tempfile.TemporaryDirectory() as td:
            installed = Path(td)
            metadata = installed / "BUILD-INFO.txt"
            root = {"version": "candidate-" + REVISION}
            valid = (f"source_sha={REVISION}\nversion={root['version']}\nos=linux\narch=amd64\n"
                     "cgo_enabled=0\nproduction=false\ngo_version=go1.27.4\n")
            for bad in (valid + "source_sha=" + REVISION + "\n", valid + "missing_separator\n", valid + "=empty_key\n"):
                with self.subTest(bad=bad):
                    metadata.write_text(bad)
                    with mock.patch.object(sbom.subprocess, "check_output") as inspect:
                        with self.assertRaisesRegex(sbom.verify.InvalidCandidate, "invalid_build_info"):
                            sbom.collect_tree(installed, REVISION, "amd64", SUMS, root)
                        inspect.assert_not_called()

    def test_duplicate_build_setting(self):
        with self.assertRaisesRegex(ValueError, "invalid binary setting"):
            self.parse(info() + "\n\tbuild\tGOOS=linux")

if __name__ == "__main__":
    unittest.main()
