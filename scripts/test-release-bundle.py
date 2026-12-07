#!/usr/bin/env python3
"""Offline release-mode regressions with real Git/tar and fixture build output."""
import hashlib
import importlib.util
import os
from pathlib import Path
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
        for name in ("package-candidate.sh", "check-release-identity.sh", "build-date.sh"):
            self.write("scripts/" + name, (HERE / name).read_text())
        self.write("Makefile", (HERE.parent / "Makefile").read_text())
        # Fixture build output is shell scripts, not Go binaries. Actual collector
        # behavior is covered separately and by the real Go release rehearsal.
        self.write("scripts/collect-release-licenses.py", "import pathlib, sys\npathlib.Path(sys.argv[-1]).write_text('third-party fixture only\\n')\n")
        self.write("scripts/collect-candidate-sbom.py", "import pathlib, sys\npathlib.Path(sys.argv[-1]).write_text('fixture SBOM only\\n')\n")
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
        # Exercise the actual Make recipes and build-date helper. Only the Go
        # compiler/linker is replaced by a fixture which records every build
        # and echoes the identity supplied in the real ldflags.
        self.build_log = self.root / "build.log"
        self.stub(tools / "go", r'''#!/bin/bash
set -eu
case "$*" in
'env GOOS'|'env GOHOSTOS') echo linux; exit;;
'env GOARCH'|'env GOHOSTARCH') echo amd64; exit;;
'env GOVERSION') echo go1.27.4; exit;;
'mod verify') echo fixture-only; exit;;
esac
[[ $# == 6 && "$1" == build && "$2" == -ldflags && "$4" == -o ]]
out="$5"
binary="${out##*/}"
[[ "$out" == "bin/$binary" && "$6" == "./cmd/$binary" ]]
prefix=github.com/avaargsh/compute-control-panel/internal/buildinfo
read -r x version y commit z built <<< "$3"
[[ "$x" == -X && "$y" == -X && "$z" == -X ]]
[[ "$version" == "$prefix.Version="* && "$commit" == "$prefix.Commit="* && "$built" == "$prefix.Date="* ]]
printf '%s\n' "$binary" >> "$CCP_FIXTURE_BUILD_LOG"
printf '#!/bin/sh\nprintf "%%s\\n" "%s %s (commit %s, built %s)"\n' "$binary" "${version#*=}" "${commit#*=}" "${built#*=}" > "$out"
chmod +x "$out"
''')
        self.env = dict(os.environ, PATH=str(tools) + ":" + os.environ["PATH"],
                        CCP_FIXTURE_BUILD_LOG=str(self.build_log), SOURCE_DATE_EPOCH="1796169600")

    def assert_builds(self, expected):
        self.assertEqual(self.build_log.read_text().splitlines(), expected)
        self.assertEqual(sorted(p.name for p in (self.repo / "bin").iterdir()), sorted(expected))

    def source_build(self, target="build", **env):
        return subprocess.run(["make", "--no-print-directory", target, "VERSION=fixture"],
                              cwd=self.repo, env=dict(self.env, **env), text=True, capture_output=True)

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
        self.assert_builds(["ccp-demo", "ccp-console", "compute-control-panel", "migrate", "kueue-observe"])
        out = self.root / "out"
        out.mkdir()
        self.assertEqual(verify.verify_candidate(archive, self.sha, out, expected_version="v0.1.0"), (self.sha, "amd64", 1))
        root = out / archive.name.removesuffix(".tar.gz")
        self.assertTrue((root / "LICENSE").is_file())
        self.assertTrue((root / "NOTICE").is_file())
        self.assertTrue((root / "SBOM.cdx.json").is_file())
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
        out = self.root / "signed-install"
        out.mkdir()

        def denied(reason, **changes):
            with self.assertRaisesRegex(verify.InvalidCandidate, "^" + reason + "$"):
                verify.verify_candidate(archive, self.sha, out, **(kwargs | changes))
            self.assertEqual(list(out.iterdir()), [], "failed signature must not publish payload")

        denied("release_key_fingerprint_mismatch", key_fingerprint="0" * 64)
        denied("release_signature_requires_version_key_signature_fingerprint", signature=None)
        denied("release_signature_requires_version_key_signature_fingerprint", expected_version=None)

        # A different real Ed25519 signer cannot pass the pinned release key.
        other_key, other_pub, other_sig = (self.root / name for name in ("other.key", "other.pub", "other.sig"))
        subprocess.run(["openssl", "genpkey", "-algorithm", "ED25519", "-out", str(other_key)], check=True)
        subprocess.run(["openssl", "pkey", "-in", str(other_key), "-pubout", "-out", str(other_pub)], check=True)
        subprocess.run(["openssl", "pkeyutl", "-sign", "-inkey", str(other_key), "-rawin",
                        "-in", str(sidecar), "-out", str(other_sig)], check=True)
        denied("release_key_fingerprint_mismatch", public_key=other_pub, signature=other_sig)
        denied("release_signature_invalid", signature=other_sig)

        # X25519 has the same DER length as Ed25519 but a different OID. Even
        # pinning that key's real fingerprint must not admit a non-signing key.
        xkey, xpub = self.root / "x.key", self.root / "x.pub"
        subprocess.run(["openssl", "genpkey", "-algorithm", "X25519", "-out", str(xkey)], check=True)
        subprocess.run(["openssl", "pkey", "-in", str(xkey), "-pubout", "-out", str(xpub)], check=True)
        xder = subprocess.check_output(["openssl", "pkey", "-pubin", "-in", str(xpub), "-outform", "DER"])
        denied("invalid_release_public_key", public_key=xpub, key_fingerprint=hashlib.sha256(xder).hexdigest())

        old = sig.read_bytes()
        sig.write_bytes(bytes([old[0] ^ 1]) + old[1:])
        denied("release_signature_invalid")
        sig.write_bytes(old)

        # A distributor who replaces both archive and checksum still cannot
        # replace the independently signed sidecar. Restore fixture bytes and
        # demonstrate that the authenticated original can actually install.
        original_archive, original_sidecar = archive.read_bytes(), sidecar.read_bytes()
        with archive.open("ab") as stream:
            stream.write(b"tampered")
        denied("archive_checksum_mismatch")
        sidecar.write_text(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")
        denied("release_signature_invalid")
        archive.write_bytes(original_archive)
        sidecar.write_bytes(original_sidecar)
        # Use the real consumer CLI for the successful authenticated install.
        command = [sys.executable, str(HERE / "verify-candidate.py"),
                   "--expect-version", "v0.1.0", "--expect-source", self.sha,
                   "--release-public-key", str(pub), "--release-signature", str(sig),
                   "--release-key-fingerprint", fingerprint, "--extract-to", str(out), str(archive)]
        missing_archive = subprocess.run(command[:-1], capture_output=True, text=True)
        self.assertEqual(missing_archive.returncode, 2)
        self.assertNotIn("signature_verified=true", missing_archive.stdout)
        self.assertEqual(list(out.iterdir()), [])
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(),
                         f"release_verify=PASS version=v0.1.0 source_sha={self.sha} os=linux arch=amd64 "
                         "binaries=5 numbered_migrations=1 extracted=yes executed=false signature_verified=true production=false")
        installed = out / archive.name.removesuffix(".tar.gz")
        self.assertEqual(sorted(p.name for p in out.iterdir()), [installed.name])
        self.assertTrue((installed / "bin/ccp-console").is_file())
        self.assertEqual((installed / "THIRD-PARTY-LICENSES.txt").read_text(), "third-party fixture only\n")

    def test_candidate_mode_builds_only_shipped_binaries(self):
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("candidate_bundle=PASS", result.stdout)
        self.assert_builds(["ccp-demo", "ccp-console", "compute-control-panel", "migrate", "kueue-observe"])
        archive = self.repo / "dist" / f"ccp-candidate-{self.sha}-linux-amd64.tar.gz"
        self.assertEqual(verify.verify_candidate(archive, self.sha), (self.sha, "amd64", 1))
        with self.assertRaises(verify.InvalidCandidate):
            verify.verify_candidate(archive, self.sha, expected_version="v0.1.0")

    def test_source_build_preserves_separate_pd_worker(self):
        result = self.source_build()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_builds(["ccp-demo", "ccp-console", "compute-control-panel", "migrate", "kueue-observe", "ccp-pd-cleanup"])
        actual = subprocess.check_output([self.repo / "bin/ccp-pd-cleanup", "--version"], text=True)
        self.assertIn(f"ccp-pd-cleanup fixture (commit {self.sha}, built ", actual)

    def test_invalid_epoch_rejects_before_build(self):
        for target in ("build", "build-candidate"):
            with self.subTest(target=target):
                result = self.source_build(target, SOURCE_DATE_EPOCH="invalid")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("SOURCE_DATE_EPOCH must be a non-negative integer", result.stderr)
                self.assertFalse(self.build_log.exists())
                self.assertFalse((self.repo / "bin").exists())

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
        for mutation in ("version", "license", "third-party", "sbom", "chart"):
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
                elif mutation == "sbom":
                    del files[root + "/SBOM.cdx.json"]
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
