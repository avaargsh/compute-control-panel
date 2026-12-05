#!/usr/bin/env python3
"""Offline release-license integration fixture; never builds CCP or publishes."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
import zipfile

COLLECTOR = Path(__file__).resolve().with_name('collect-release-licenses.py')
NAMES = ('ccp-demo', 'ccp-console', 'compute-control-panel', 'migrate', 'kueue-observe')
MODULE = 'example.com/fixture'
VERSION = 'v1.0.0'
LEGAL = b'Synthetic fixture legal text. Not a production license.\n'


class LicenseCollectionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temporary = TemporaryDirectory(prefix='ccp-release-licenses-')
        cls.addClassCleanup(temporary.cleanup)
        root = Path(temporary.name)
        proxy = root / 'proxy' / MODULE / '@v'
        proxy.mkdir(parents=True)
        mod = f'module {MODULE}\n\ngo 1.23.0\n'
        source = 'package fixture\nfunc Value() int {return 7}\n'
        (proxy / f'{VERSION}.mod').write_text(mod)
        (proxy / f'{VERSION}.info').write_text(json.dumps({
            'Version': VERSION, 'Time': '2020-01-01T00:00:00Z'}))
        with zipfile.ZipFile(proxy / f'{VERSION}.zip', 'w') as archive:
            for name, data in {'go.mod': mod, 'fixture.go': source,
                               'LICENSE': LEGAL, 'NOTICE': LEGAL}.items():
                archive.writestr(f'{MODULE}@{VERSION}/{name}', data)
        cls.app = root / 'app'
        cls.app.mkdir()
        cls.mod = f'module example.com/app\n\ngo 1.23.0\n\nrequire {MODULE} {VERSION}\n'
        (cls.app / 'go.mod').write_text(cls.mod)
        (cls.app / 'main.go').write_text(
            f'package main\nimport "{MODULE}"\nfunc main(){{println(fixture.Value())}}\n')
        cls.cache = root / 'modules'
        cls.env = dict(os.environ, GOENV='off', GOPROXY=(root / 'proxy').as_uri(),
                       GOSUMDB='off', GOPRIVATE='', GONOPROXY='none', GONOSUMDB='none',
                       GOTOOLCHAIN='local', GOWORK='off', GOMODCACHE=str(cls.cache),
                       CGO_ENABLED='0', GOFLAGS='-mod=readonly')
        cls.command('go', 'mod', 'download', MODULE)
        cls.command('go', 'build', '-o', 'original', '.')
        cls.sums = (cls.app / 'go.sum').read_bytes()
        replacement = cls.app / 'replacement'
        replacement.mkdir()
        (replacement / 'go.mod').write_text(mod)
        (replacement / 'fixture.go').write_text(source)
        try:
            (cls.app / 'go.mod').write_text(cls.mod + f'\nreplace {MODULE} => ./replacement\n')
            cls.command('go', 'build', '-o', 'replaced', '.')
        finally:
            (cls.app / 'go.mod').write_text(cls.mod)
            (cls.app / 'go.sum').write_bytes(cls.sums)

    @classmethod
    def command(cls, *args, success=True, expected=None):
        result = subprocess.run(args, cwd=cls.app, env=cls.env, text=True,
                                capture_output=True, timeout=120)
        output = result.stdout + result.stderr
        if (result.returncode == 0) != success or (expected and expected not in output):
            raise AssertionError(f'Unexpected subprocess result {args}: {output}')
        return output

    def setUp(self):
        temporary = TemporaryDirectory(dir=self.app)
        self.addCleanup(temporary.cleanup)
        self.bins = Path(temporary.name)
        for name in NAMES:
            shutil.copy2(self.app / 'original', self.bins / name)
        self.out = self.bins / 'licenses.txt'

    def collect(self, success=True, expected=None):
        return self.command(sys.executable, str(COLLECTOR), '--bin-dir', str(self.bins),
                            '--output', str(self.out), success=success, expected=expected)

    def test_real_linked_module_and_legal_text_deduplication(self):
        self.collect(expected='legal_approval=false')
        raw = self.out.read_bytes()
        self.assertIn(b'Linked modules: 1\n', raw)
        self.assertEqual(raw.count(LEGAL), 1)
        self.assertIn(hashlib.sha256(LEGAL).hexdigest().encode(), raw)
        for name in ('LICENSE', 'NOTICE'):
            self.assertIn(f'{MODULE}@{VERSION} {name}'.encode(), raw)
        self.assertEqual((self.app / 'go.sum').read_bytes(), self.sums)

    def test_refuse_existing_output(self):
        self.out.write_bytes(b'keep existing output')
        self.collect(False, 'FileExistsError')
        self.assertEqual(self.out.read_bytes(), b'keep existing output')

    def test_missing_binary(self):
        (self.bins / NAMES[-1]).unlink()
        self.collect(False, 'missing built binary')
        self.assertFalse(self.out.exists())

    def test_symlink_binary(self):
        path = self.bins / NAMES[-1]
        path.unlink()
        path.symlink_to(self.app / 'original')
        self.collect(False, 'missing built binary')
        self.assertFalse(self.out.exists())

    def test_missing_module_checksum(self):
        path = self.app / 'go.sum'
        try:
            path.write_bytes(b'')
            self.collect(False, 'module checksum absent from go.sum')
            self.assertFalse(self.out.exists())
        finally:
            path.write_bytes(self.sums)

    def test_replaced_linked_module(self):
        shutil.copy2(self.app / 'replaced', self.bins / NAMES[-1])
        self.collect(False, 'unidentified linked module')
        self.assertFalse(self.out.exists())

    def test_modified_module_cache(self):
        path = self.cache / f'{MODULE}@{VERSION}' / 'LICENSE'
        original, mode = path.read_bytes(), path.stat().st_mode & 0o777
        try:
            path.chmod(0o600)
            path.write_bytes(b'Modified fixture legal text\n')
            self.collect(False, 'has been modified')
            self.assertFalse(self.out.exists())
        finally:
            path.write_bytes(original)
            path.chmod(mode)


if __name__ == '__main__':
    unittest.main(verbosity=2)
