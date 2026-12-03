#!/usr/bin/env python3
"""Offline release-mode regressions with real Git/tar and fixture build output."""
import hashlib
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("verify", HERE / "verify-candidate.py")
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)


class ReleaseBundleTest(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.addCleanup(self.work.cleanup)
        self.root = Path(self.work.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        for name in ("package-candidate.sh", "check-release-identity.sh"):
            self.write("scripts/" + name, (HERE / name).read_text())
        self.write("scripts/build-date.sh", "echo 2026-12-02T00:00:00Z\n")
        # Fixture build output is shell scripts, not Go binaries. Actual collector
        # behavior is covered separately and by the real Go release rehearsal.
        self.write("scripts/collect-release-licenses.py", "import pathlib, sys\npathlib.Path(sys.argv[-1]).write_text('third-party fixture only\\n')\n")
        self.write(".gitignore", "bin/\ndist/\n")
        self.write("scripts/save-gpu-observation.sh", "fixture\n")
        for name in ("docs/operations/CANDIDATE-BUNDLE.md", "docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md", "docs/product/DEMO-CONSOLE-QUICKSTART.md", "docs/security/CONSOLE-SESSION-V0.md", "native/nvml_probe/main.c", "native/nvml_probe/README.md", "migrations/0001_core.sql", "LICENSE", "NOTICE"):
            self.write(name, "fixture only\n")
        for name in verify.CHART_FILES:
            self.write(name, "fixture chart only\n")
        self.git("init", "-q")
        self.commit()
        self.pin()
        tools = self.root / "tools"
        tools.mkdir()
        self.stub(tools / "go", '''#!/bin/bash
case "$*" in
'env GOOS'|'env GOHOSTOS') echo linux;;
'env GOARCH'|'env GOHOSTARCH') echo amd64;;
'env GOVERSION') echo go1.27.4;;
'mod verify') echo fixture-only;;
*) exit 99;;
esac
''')
        self.stub(tools / "make", '''#!/bin/bash
set -eu
[[ "$1" == build && "$2" == VERSION=* ]]
version="${2#VERSION=}"
revision="$(git rev-parse HEAD)"
mkdir bin
for b in ccp-demo ccp-console compute-control-panel migrate kueue-observe; do
  printf '#!/bin/sh\\nprintf "%%s\\\\n" "%s %s (commit %s, built 2026-12-02T00:00:00Z)"\\n' "$b" "$version" "$revision" > "bin/$b"
  chmod +x "bin/$b"
done
''')
        self.env = dict(os.environ, PATH=str(tools) + ":" + os.environ["PATH"])

    def write(self, name, data):
        path = self.repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(data)

    def stub(self, path, data):
        path.write_text(data)
        path.chmod(0o755)

    def git(self, *args):
        return subprocess.check_output(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", *args], cwd=self.repo, text=True).strip()

    def commit(self):
        self.git("add", ".")
        self.git("commit", "-qm", "fixture")
        self.sha = self.git("rev-parse", "HEAD")

    def pin(self):
        self.git("update-ref", "refs/remotes/origin/main", self.sha)
        self.git("tag", "-f", "v0.1.0", self.sha)

    def package(self, *args):
        return subprocess.run(["bash", "scripts/package-candidate.sh", *args], cwd=self.repo, env=self.env, text=True, capture_output=True)

    def release(self):
        result = self.package("--release", "v0.1.0", self.sha)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("release_bundle=PASS", result.stdout)
        return self.repo / "dist" / f"ccp-release-v0.1.0-{self.sha}-linux-amd64.tar.gz"

    def test_release_explicit_version_and_license(self):
        archive = self.release()
        out = self.root / "out"
        out.mkdir()
        self.assertEqual(verify.verify_candidate(archive, self.sha, out, expected_version="v0.1.0"), (self.sha, "amd64", 1))
        root = out / archive.name.removesuffix(".tar.gz")
        self.assertTrue((root / "LICENSE").is_file())
        self.assertTrue((root / "NOTICE").is_file())
        for name in verify.CHART_FILES:
            self.assertEqual((root / name).read_text(), "fixture chart only\n")
        self.assertEqual((root / "THIRD-PARTY-LICENSES.txt").read_text(), "third-party fixture only\n")
        for name in verify.BINARIES:
            self.assertIn("v0.1.0 (commit " + self.sha, subprocess.check_output([root / name, "--version"], text=True))
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha)
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha, expected_version="v0.2.0")
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, "b" * 40, expected_version="v0.1.0")

    def test_signed_release_requires_trusted_key_and_exact_sidecar(self):
        archive = self.release()
        key, pub, sig = (self.root / name for name in ("key.pem", "pub.pem", "release.sig"))
        sidecar = archive.with_name(archive.name + ".sha256")
        subprocess.run(["openssl", "genpkey", "-algorithm", "ED25519", "-out", str(key)], check=True)
        subprocess.run(["openssl", "pkey", "-in", str(key), "-pubout", "-out", str(pub)], check=True)
        der = subprocess.check_output(["openssl", "pkey", "-pubin", "-in", str(pub), "-outform", "DER"])
        fingerprint = hashlib.sha256(der).hexdigest()
        subprocess.run(["openssl", "pkeyutl", "-sign", "-inkey", str(key), "-rawin",
                        "-in", str(sidecar), "-out", str(sig)], check=True)
        kwargs = dict(expected_version="v0.1.0", public_key=pub, signature=sig,
                      key_fingerprint=fingerprint)
        self.assertEqual(verify.verify_candidate(archive, self.sha, **kwargs), (self.sha, "amd64", 1))
        # Exercise the consumer CLI, including its mandatory archive argument,
        # signed extraction and exact success marker, not just the Python API.
        out = self.root / "signed-out"
        out.mkdir()
        command = [sys.executable, str(HERE / "verify-candidate.py"),
                   "--expect-version", "v0.1.0", "--expect-source", self.sha,
                   "--release-public-key", str(pub), "--release-signature", str(sig),
                   "--release-key-fingerprint", fingerprint, "--extract-to", str(out), str(archive)]
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("extracted=yes executed=false signature_verified=true production=false", result.stdout)
        self.assertTrue((out / archive.name.removesuffix(".tar.gz") / "bin/ccp-console").is_file())
        missing_archive = subprocess.run(command[:-1], capture_output=True, text=True)
        self.assertEqual(missing_archive.returncode, 2)
        self.assertNotIn("signature_verified=true", missing_archive.stdout)
        for changed in (dict(key_fingerprint="0" * 64), dict(signature=None), dict(expected_version=None)):
            with self.subTest(changed=changed), self.assertRaises(verify.InvalidCandidate):
                verify.verify_candidate(archive, self.sha, **(kwargs | changed))
        old = sig.read_bytes()
        sig.write_bytes(bytes([old[0] ^ 1]) + old[1:])
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha, **kwargs)
        sig.write_bytes(old)
        # A distributor who replaces both archive and checksum still cannot
        # replace the independently signed sidecar.
        with archive.open("ab") as stream:
            stream.write(b"tampered")
        sidecar.write_text(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha, **kwargs)

    def test_candidate_mode_unchanged(self):
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("candidate_bundle=PASS", result.stdout)
        archive = self.repo / "dist" / f"ccp-candidate-{self.sha}-linux-amd64.tar.gz"
        self.assertEqual(verify.verify_candidate(archive, self.sha), (self.sha, "amd64", 1))
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha, expected_version="v0.1.0")

    def test_missing_license_rejects_before_build(self):
        (self.repo / "LICENSE").unlink()
        self.commit()
        self.pin()
        result = self.package("--release", "v0.1.0", self.sha)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.repo / "bin").exists())
        self.assertFalse((self.repo / "dist").exists())

    def test_bad_arguments_or_wrong_sha_reject_before_build(self):
        for args in (("--release", "v0.1.0", "b" * 40), ("--release", "v0.01.0", self.sha), ("--unknown",), ("--release", "v0.1.0")):
            with self.subTest(args=args):
                self.assertNotEqual(self.package(*args).returncode, 0)
                self.assertFalse((self.repo / "bin").exists())
                self.assertFalse((self.repo / "dist").exists())

    def test_release_manifest_and_identity_tamper_rejected(self):
        archive = self.release()
        with tarfile.open(archive, "r:gz") as tar:
            members = [(m, tar.extractfile(m).read() if m.isfile() else None) for m in tar]
        for mutation in ("version", "license", "third-party", "chart"):
            with self.subTest(mutation=mutation):
                import io
                root = archive.name.removesuffix(".tar.gz")
                files = {m.name: data for m, data in members if data is not None}
                if mutation == "version":
                    key = root + "/BUILD-INFO.txt"
                    files[key] = files[key].replace(b"version=v0.1.0", b"version=v0.2.0")
                elif mutation == "license":
                    del files[root + "/LICENSE"]
                elif mutation == "third-party":
                    del files[root + "/THIRD-PARTY-LICENSES.txt"]
                else:
                    del files[root + "/charts/ccp-console-reader/Chart.yaml"]
                manifest = root + "/SHA256SUMS"
                files[manifest] = "".join(f"{hashlib.sha256(data).hexdigest()}  ./{name[len(root)+1:]}\n" for name, data in sorted(files.items()) if name != manifest).encode()
                with tarfile.open(archive, "w:gz") as tar:
                    for name, data in files.items():
                        info = tarfile.TarInfo(name)
                        info.size = len(data)
                        tar.addfile(info, io.BytesIO(data))
                archive.with_name(archive.name + ".sha256").write_text(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")
                with self.assertRaises(verify.InvalidCandidate):
                    verify.verify_candidate(archive, self.sha, expected_version="v0.1.0")


if __name__ == "__main__":
    unittest.main()
