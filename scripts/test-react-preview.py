#!/usr/bin/env python3
"""Offline negative controls for the preview archive and npm attribution."""
import hashlib
import io
import json
import os
from pathlib import Path
import tarfile
import subprocess
import tempfile
import unittest
from unittest import mock
from importlib.util import spec_from_file_location, module_from_spec

def load(name):
    spec = spec_from_file_location(name, Path(__file__).with_name(name + ".py"))
    m = module_from_spec(spec)
    spec.loader.exec_module(m)
    return m

verify = load("verify-react-preview")
collect = load("collect-react-preview")
SHA = "a" * 40
LOCK = "b" * 64
ROOT = "ccp-react-preview-" + SHA + "-linux-amd64"

def sha(data):
    return hashlib.sha256(data).hexdigest()

class PreviewArchive(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name)
        self.archive = self.path / (ROOT + ".tar.gz")
        self.files = {name: b"fixture\n" for name in verify.REQUIRED}
        self.files["BUILD-INFO.txt"] = ("source_sha=" + SHA + "\nversion=react-preview-" + SHA +
            "\nbuild_date=2026-12-04T00:00:00Z\nos=linux\narch=amd64\ngo_version=go1.27.4\nnode_version=v22.0.0\nnpm_version=10.0.0\nnpm_lock_sha256=" + LOCK +
            "\ncgo_enabled=0\nproduction=false\nlegal_approval=false\n").encode()
        self.files["SBOM.cdx.json"] = json.dumps({"bomFormat": "CycloneDX", "specVersion": "1.6",
            "metadata": {"component": {"bom-ref": "react-preview:" + SHA, "version": "react-preview-" + SHA},
                "properties": [{"name": "ccp:npm_lock_sha256", "value": LOCK}]},
            "components": [{"bom-ref": "binary:" + Path(name).name,
                            "hashes": [{"alg": "SHA-256", "content": sha(self.files[name])}]} for name in verify.EXECUTABLES]}).encode()

    def make(self, extra=None, tamper=False):
        self.files["SHA256SUMS"] = "".join(f"{sha(data)}  ./{name}\n" for name, data in sorted(self.files.items()) if name != "SHA256SUMS").encode()
        with tarfile.open(self.archive, "w:gz") as tar:
            for name, data in self.files.items():
                if tamper and name == "bin/ccp-demo":
                    data += b"tamper"
                m = tarfile.TarInfo(ROOT + "/" + name)
                m.size = len(data)
                tar.addfile(m, io.BytesIO(data))
            if extra:
                tar.addfile(extra)
        digest = sha(self.archive.read_bytes())
        self.archive.with_name(self.archive.name + ".sha256").write_text(digest + "  " + self.archive.name + "\n")
        return digest

    def test_valid_and_no_overwrite(self):
        digest = self.make()
        self.assertEqual(verify.verify(self.archive, SHA, digest, self.path), (SHA, "amd64"))
        self.assertEqual((self.path / ROOT / "bin/ccp-demo").stat().st_mode & 0o777, 0o755)
        with self.assertRaises(FileExistsError):
            verify.verify(self.archive, SHA, digest, self.path)

    def test_wrong_trusted_identity_and_payload(self):
        digest = self.make()
        for revision, checksum in [("c"*40, digest), (SHA, "d"*64)]:
            with self.assertRaises(verify.base.InvalidCandidate):
                verify.verify(self.archive, revision, checksum)
        self.archive.write_bytes(self.archive.read_bytes() + b"x")
        with self.assertRaisesRegex(verify.base.InvalidCandidate, "archive_checksum_mismatch"):
            verify.verify(self.archive, SHA, digest)
        with self.assertRaisesRegex(verify.base.InvalidCandidate, "manifest_mismatch"):
            verify.verify(self.archive, SHA, self.make(tamper=True))

    def test_container_packaging_denies_wrong_digest_before_docker(self):
        digest = self.make()
        fake = self.path / "fake-bin"
        fake.mkdir()
        marker = self.path / "docker-called"
        docker = fake / "docker"
        docker.write_text('#!/bin/sh\ntouch "$CCP_DOCKER_MARKER"\nexit 99\n')
        docker.chmod(0o755)
        out = self.path / "output"
        out.mkdir()
        script = Path(__file__).with_name("package-react-container.sh").resolve()
        env = dict(os.environ, PATH=str(fake) + os.pathsep + os.environ["PATH"],
                   CCP_DOCKER_MARKER=str(marker))
        result = subprocess.run(["bash", str(script), str(self.archive), SHA, "d" * 64, str(out)],
                                capture_output=True, text=True, env=env)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("archive_trusted_digest_mismatch", result.stderr)
        self.archive.write_bytes(self.archive.read_bytes() + b"tampered")
        result = subprocess.run(["bash", str(script), str(self.archive), SHA, digest, str(out)],
                                capture_output=True, text=True, env=env)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("archive_checksum_mismatch", result.stderr)
        self.assertFalse(marker.exists(), "untrusted archive must never reach Docker")
        self.assertEqual(list(out.iterdir()), [], "failed packaging leaves no archive")

    def test_unexpected_traversal_symlink_and_duplicate(self):
        for name, kind in [("migrations/0001_bad.sql", tarfile.REGTYPE), ("../escape", tarfile.REGTYPE),
                           ("bin/ccp-demo", tarfile.REGTYPE), ("surprise", tarfile.SYMTYPE)]:
            m = tarfile.TarInfo(ROOT + "/" + name)
            m.type = kind
            if kind == tarfile.SYMTYPE:
                m.linkname = "/etc/passwd"
            with self.subTest(name=name), self.assertRaises(verify.base.InvalidCandidate):
                verify.verify(self.archive, SHA, self.make(extra=m))

    def test_duplicate_build_info_rejected_even_with_valid_archive_digest(self):
        self.files["BUILD-INFO.txt"] += ("source_sha=" + SHA + "\n").encode()
        with self.assertRaisesRegex(verify.base.InvalidCandidate, "invalid_build_info"):
            verify.verify(self.archive, SHA, self.make(), self.path)
        self.assertFalse((self.path / ROOT).exists())

    def test_collect_validates_tags_in_the_same_single_binary_inspection(self):
        # Real collector and SBOM generation, with fixture Go build metadata
        # and npm attribution. Actual npm lock/build evidence is tested separately.
        web = self.path / "web"
        (web / "dist/assets").mkdir(parents=True)
        (web / "dist/index.html").write_text("demo")
        (web / "dist/live.html").write_text("live")
        (web / "dist/assets/main.js").write_text("fixture")
        (web / "package-lock.json").write_text("{}")
        lock = sha((web / "package-lock.json").read_bytes())
        module, version, checksum = next(line.split() for line in Path("go.sum").read_text().splitlines()
                                        if "/go.mod " not in line)
        entries = {"react": ({"version": "1.0.0", "license": "MIT", "integrity": "sha512-YQ=="}, "fixture"),
                   "vite": ({"version": "1.0.0", "license": "MIT", "integrity": "sha512-YQ=="}, "fixture")}
        for tag in ("ccp_react", "", "other"):
            with self.subTest(tag=tag):
                payload = self.path / ("payload-" + (tag or "missing"))
                (payload / "bin").mkdir(parents=True)
                (payload / "BUILD-INFO.txt").write_bytes(self.files["BUILD-INFO.txt"].replace(LOCK.encode(), lock.encode()))
                for name in collect.NAMES:
                    (payload / "bin" / name).write_text("fixture, not Go executable")
                def inspect(args, **kwargs):
                    if args == ["go", "env", "GOVERSION"]:
                        return "go1.27.4\n"
                    self.assertEqual(args[:3], ["go", "version", "-m"])
                    name = Path(args[3]).name
                    lines = [args[3] + ": go1.27.4",
                             "\tpath\tgithub.com/avaargsh/compute-control-panel/cmd/" + name,
                             f"\tdep\t{module}\t{version}\t{checksum}",
                             "\tbuild\tGOOS=linux", "\tbuild\tGOARCH=amd64", "\tbuild\tCGO_ENABLED=0",
                             f"\tbuild\tvcs.revision={SHA}", "\tbuild\tvcs.modified=false"]
                    if tag:
                        lines.append("\tbuild\t-tags=" + tag)
                    return "\n".join(lines)
                with mock.patch.object(collect, "npm_evidence", return_value=entries), \
                        mock.patch.object(collect.sbom.subprocess, "check_output", side_effect=inspect) as run:
                    if tag == "ccp_react":
                        collect.collect(payload, web, SHA)
                        reads = [call.args[0][3] for call in run.call_args_list
                                 if call.args[0][:3] == ["go", "version", "-m"]]
                        self.assertCountEqual(reads, [str(payload / "bin" / name) for name in collect.NAMES])
                        bom = json.loads((payload / "SBOM.cdx.json").read_text())
                        self.assertEqual(bom["metadata"]["component"]["bom-ref"], "react-preview:" + SHA)
                    else:
                        with self.assertRaises(ValueError):
                            collect.collect(payload, web, SHA)
                        self.assertFalse((payload / "SBOM.cdx.json").exists())

    def test_missing_license_and_sbom_binary_binding(self):
        self.files["SBOM.cdx.json"] = self.files["SBOM.cdx.json"].replace(sha(b"fixture\n").encode(), b"0"*64)
        with self.assertRaisesRegex(verify.base.InvalidCandidate, "sbom_binary_checksum_mismatch"):
            verify.verify(self.archive, SHA, self.make())
        del self.files["THIRD-PARTY-NPM-LICENSES.txt"]
        with self.assertRaisesRegex(verify.base.InvalidCandidate, "missing_required_files"):
            verify.verify(self.archive, SHA, self.make())

class NPMLicenses(unittest.TestCase):
    def test_actual_lock_and_build_evidence(self):
        # CI runs after real npm ci + build, not a fabricated package fixture.
        root = Path("web")
        entries = collect.npm_evidence(root)
        self.assertEqual(set(entries), {"react", "react-dom", "scheduler", "@tanstack/query-core", "@tanstack/react-query", "vite"})

    def test_missing_or_changed_observed_text(self):
        with tempfile.TemporaryDirectory() as td:
            web = Path(td)
            (web / "dist").mkdir()
            packages = {"": {}}
            for name in ("react", "vite"):
                path = web / "node_modules" / name
                path.mkdir(parents=True)
                meta = {"version": "1.0.0", "license":"MIT", "integrity":"sha512-YQ=="}
                if name == "vite":
                    meta["dev"] = True
                packages["node_modules/" + name] = meta
                (path / "package.json").write_text(json.dumps({"name": name, **meta}))
                (path / ("LICENSE.md" if name == "vite" else "LICENSE")).write_text("fixture license\n")
            (web / "package-lock.json").write_text(json.dumps({"lockfileVersion":3,"packages":packages}))
            report = web / "dist/third-party-licenses.json"
            for evidence in [[], [{"name":"react","version":"1.0.0","identifier":"MIT","text":"substituted"}]]:
                report.write_text(json.dumps(evidence))
                with self.assertRaises(ValueError):
                    collect.npm_evidence(web)

if __name__ == "__main__":
    unittest.main()
